package scheduler

import (
	"context"
	"errors"
	"strings"
	"time"

	"engram/internal/apperror"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

const (
	// DefaultScheduleTimezone is the built-in fallback timezone for scheduled tasks.
	DefaultScheduleTimezone = "Asia/Singapore"
)

// SupportedScheduleTimezones lists all allowed system-wide scheduler timezone options.
var SupportedScheduleTimezones = []string{"Asia/Singapore", "UTC"}

// SchedulerSettings configures persistent global defaults for scheduled tasks.
type SchedulerSettings struct {
	Timezone  string     `json:"timezone"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// UpdateSchedulerSettingsRequest updates the persistent scheduler timezone setting.
type UpdateSchedulerSettingsRequest struct {
	Timezone *string `json:"timezone"`
}

// DefaultSettings returns the built-in scheduler system settings.
func DefaultSettings() SchedulerSettings {
	return SchedulerSettings{
		Timezone: DefaultScheduleTimezone,
	}
}

// IsSupportedTimezone reports whether tz is one of the supported system timezone options.
func IsSupportedTimezone(tz string) bool {
	for _, candidate := range SupportedScheduleTimezones {
		if tz == candidate {
			return true
		}
	}
	return false
}

// Validate checks that the configured scheduler timezone is supported.
func (s SchedulerSettings) Validate() error {
	tz := strings.TrimSpace(s.Timezone)
	if !IsSupportedTimezone(tz) {
		return apperror.New(apperror.CodeInvalidArgument, "timezone must be UTC or Asia/Singapore")
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return apperror.New(apperror.CodeInvalidArgument, "invalid schedule timezone")
	}
	return nil
}

// GetSettings loads persisted scheduler settings or returns built-in defaults when unconfigured.
func (s *Scheduler) GetSettings(ctx context.Context) (SchedulerSettings, error) {
	settings := DefaultSettings()
	if s == nil || s.pool == nil {
		return settings, nil
	}

	var updatedAt pgtype.Timestamptz
	err := s.pool.QueryRow(ctx, `
		SELECT timezone, updated_at
		FROM scheduler_settings
		WHERE id = 'default'
	`).Scan(&settings.Timezone, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultSettings(), nil
	}
	if err != nil {
		return settings, apperror.Wrap(apperror.CodeInternalError, "query scheduler settings", err)
	}
	if !IsSupportedTimezone(strings.TrimSpace(settings.Timezone)) {
		settings.Timezone = DefaultScheduleTimezone
	}
	if updatedAt.Valid {
		t := updatedAt.Time
		settings.UpdatedAt = &t
	}
	return settings, nil
}

// DefaultTimezone returns the active system-wide scheduler timezone, falling back to Asia/Singapore.
func (s *Scheduler) DefaultTimezone(ctx context.Context) string {
	settings, err := s.GetSettings(ctx)
	if err != nil || !IsSupportedTimezone(strings.TrimSpace(settings.Timezone)) {
		return DefaultScheduleTimezone
	}
	return strings.TrimSpace(settings.Timezone)
}

// UpdateSettings persists the scheduler timezone, updates scheduled tasks to use it, and wakes the scheduler.
func (s *Scheduler) UpdateSettings(ctx context.Context, req UpdateSchedulerSettingsRequest) (SchedulerSettings, error) {
	if req.Timezone == nil {
		return SchedulerSettings{}, apperror.New(apperror.CodeInvalidArgument, "timezone is required")
	}
	nextTZ := strings.TrimSpace(*req.Timezone)
	candidate := SchedulerSettings{Timezone: nextTZ}
	if err := candidate.Validate(); err != nil {
		return SchedulerSettings{}, err
	}
	if s == nil || s.pool == nil {
		return SchedulerSettings{}, apperror.New(apperror.CodeInternalError, "scheduler not initialized")
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return SchedulerSettings{}, apperror.Wrap(apperror.CodeInternalError, "begin scheduler settings tx", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		INSERT INTO scheduler_settings (id) VALUES ('default') ON CONFLICT (id) DO NOTHING
	`); err != nil {
		return SchedulerSettings{}, apperror.Wrap(apperror.CodeInternalError, "ensure scheduler settings row", err)
	}

	var currentTZ string
	if err := tx.QueryRow(ctx, `
		SELECT timezone
		FROM scheduler_settings
		WHERE id = 'default'
		FOR UPDATE
	`).Scan(&currentTZ); err != nil {
		return SchedulerSettings{}, apperror.Wrap(apperror.CodeInternalError, "lock scheduler settings", err)
	}

	var updatedAt time.Time
	if err := tx.QueryRow(ctx, `
		UPDATE scheduler_settings
		SET timezone = $1,
		    updated_at = now()
		WHERE id = 'default'
		RETURNING updated_at
	`, nextTZ).Scan(&updatedAt); err != nil {
		return SchedulerSettings{}, apperror.Wrap(apperror.CodeInternalError, "save scheduler settings", err)
	}

	type taskRow struct {
		name            string
		enabled         bool
		scheduleType    string
		cronExpression  string
		intervalSeconds int64
		nextRunAt       *time.Time
	}
	rows, err := tx.Query(ctx, `
		SELECT name, enabled, schedule_type, cron_expression, interval_seconds, next_run_at
		FROM scheduled_tasks
		FOR UPDATE
	`)
	if err != nil {
		return SchedulerSettings{}, apperror.Wrap(apperror.CodeInternalError, "lock scheduled tasks for timezone update", err)
	}
	var tasks []taskRow
	for rows.Next() {
		var item taskRow
		if err := rows.Scan(&item.name, &item.enabled, &item.scheduleType, &item.cronExpression, &item.intervalSeconds, &item.nextRunAt); err != nil {
			rows.Close()
			return SchedulerSettings{}, apperror.Wrap(apperror.CodeInternalError, "scan scheduled task for timezone update", err)
		}
		tasks = append(tasks, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return SchedulerSettings{}, apperror.Wrap(apperror.CodeInternalError, "iterate scheduled tasks for timezone update", err)
	}

	now := time.Now().UTC()
	for _, item := range tasks {
		nextRun := item.nextRunAt
		if !item.enabled {
			nextRun = nil
		} else if item.scheduleType != "" && item.scheduleType != "interval" {
			computed, err := nextScheduledRun(item.scheduleType, item.cronExpression, nextTZ, item.intervalSeconds, now)
			if err != nil {
				return SchedulerSettings{}, apperror.Wrap(apperror.CodeInvalidArgument, "recalculate next run for "+item.name, err)
			}
			nextRun = &computed
		}
		if _, err := tx.Exec(ctx, `
			UPDATE scheduled_tasks
			SET timezone = $2,
			    next_run_at = $3,
			    updated_at = $4
			WHERE name = $1
		`, item.name, nextTZ, nextRun, now); err != nil {
			return SchedulerSettings{}, apperror.Wrap(apperror.CodeInternalError, "apply timezone to scheduled task "+item.name, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return SchedulerSettings{}, apperror.Wrap(apperror.CodeInternalError, "commit scheduler settings", err)
	}

	s.notifyWakeup()

	return SchedulerSettings{
		Timezone:  nextTZ,
		UpdatedAt: &updatedAt,
	}, nil
}
