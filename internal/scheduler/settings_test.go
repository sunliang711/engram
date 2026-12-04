package scheduler

import (
	"context"
	"os"
	"testing"
	"time"

	"engram/internal/config"
	"engram/internal/db"
	"engram/internal/observability"
)

func TestSchedulerSettings_ValidationAndDefaults(t *testing.T) {
	def := DefaultSettings()
	if def.Timezone != "Asia/Singapore" {
		t.Fatalf("expected default timezone Asia/Singapore, got %q", def.Timezone)
	}
	if err := def.Validate(); err != nil {
		t.Fatalf("expected default settings to validate: %v", err)
	}
	for _, valid := range []string{"UTC", "Asia/Singapore", "Asia/Shanghai", "America/New_York", "Europe/London", "Asia/Tokyo"} {
		if err := (SchedulerSettings{Timezone: valid}).Validate(); err != nil {
			t.Fatalf("expected %q to validate: %v", valid, err)
		}
	}

	for _, bad := range []string{"", " ", "Local", "invalid/zone", "Mars/Olympus"} {
		if err := (SchedulerSettings{Timezone: bad}).Validate(); err == nil {
			t.Fatalf("expected validation error for timezone %q", bad)
		}
	}

	var nilSched *Scheduler
	got, err := nilSched.GetSettings(context.Background())
	if err != nil || got != def {
		t.Fatalf("nil scheduler GetSettings = %+v, err=%v", got, err)
	}
	if tz := nilSched.DefaultTimezone(context.Background()); tz != DefaultScheduleTimezone {
		t.Fatalf("nil scheduler DefaultTimezone = %q, want %q", tz, DefaultScheduleTimezone)
	}
}

func TestSchedulerSettings_UpdateAppliesToScheduledTasks(t *testing.T) {
	dsn := os.Getenv("ENGRAM_SCHEDULER_TEST_DSN")
	if dsn == "" {
		t.Skip("ENGRAM_SCHEDULER_TEST_DSN is required for scheduler settings PostgreSQL tests")
	}

	ctx := context.Background()
	cfg := config.Default()
	cfg.Database.DSN = dsn
	cfg.Database.AutoMigrate = true
	database, err := db.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)

	s := New(database.Pool, cfg.Scheduler, nil, nil, observability.NewLogger("error", nil))
	if err := s.Register(TaskSpec{
		Name:            "tz_calendar_test",
		DefaultInterval: time.Hour,
		Run:             func(context.Context, map[string]any) (TaskResult, error) { return TaskResult{}, nil },
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(TaskSpec{
		Name:            "tz_interval_test",
		DefaultInterval: 15 * time.Minute,
		Run:             func(context.Context, map[string]any) (TaskResult, error) { return TaskResult{}, nil },
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = database.Pool.Exec(ctx, `DELETE FROM scheduled_tasks WHERE name IN ('tz_calendar_test', 'tz_interval_test', 'tz_new_task_test')`)
		_, _ = database.Pool.Exec(ctx, `DELETE FROM scheduler_settings`)
	})

	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}

	enabled := true
	kind, expr, zone := "daily", "0 0 * * *", "Asia/Singapore"
	if _, err := s.UpdateTask(ctx, UpdateTaskRequest{
		Name:           "tz_calendar_test",
		Enabled:        &enabled,
		ScheduleType:   &kind,
		CronExpression: &expr,
		Timezone:       &zone,
	}, "test"); err != nil {
		t.Fatal(err)
	}

	utc := "UTC"
	updatedSettings, err := s.UpdateSettings(ctx, UpdateSchedulerSettingsRequest{Timezone: &utc})
	if err != nil || updatedSettings.Timezone != "UTC" || updatedSettings.UpdatedAt == nil {
		t.Fatalf("UpdateSettings(UTC) = %+v err=%v", updatedSettings, err)
	}

	calTask, err := s.GetTask(ctx, "tz_calendar_test")
	if err != nil || calTask.Timezone != "UTC" || calTask.NextRunAt == nil {
		t.Fatalf("calendar task after UTC update: %+v err=%v", calTask, err)
	}
	if calTask.NextRunAt.UTC().Hour() != 0 || calTask.NextRunAt.UTC().Minute() != 0 {
		t.Fatalf("expected next run at 00:00 UTC, got %s", calTask.NextRunAt.UTC().Format(time.RFC3339))
	}

	intTask, err := s.GetTask(ctx, "tz_interval_test")
	if err != nil || intTask.Timezone != "UTC" {
		t.Fatalf("interval task after UTC update: %+v err=%v", intTask, err)
	}

	// Empty timezone in preview must use the persisted system setting.
	previewTimes, err := s.PreviewSchedule(ctx, SchedulePreviewRequest{
		ScheduleType:   "daily",
		CronExpression: "0 0 * * *",
	}, time.Date(2026, 12, 4, 1, 0, 0, 0, time.UTC))
	if err != nil || len(previewTimes) != 5 || previewTimes[0].UTC().Hour() != 0 {
		t.Fatalf("preview with persisted UTC setting = %v err=%v", previewTimes, err)
	}

	// Newly synced tasks inherit the configured timezone.
	if err := s.Register(TaskSpec{
		Name:            "tz_new_task_test",
		DefaultInterval: time.Hour,
		Run:             func(context.Context, map[string]any) (TaskResult, error) { return TaskResult{}, nil },
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	newTask, err := s.GetTask(ctx, "tz_new_task_test")
	if err != nil || newTask.Timezone != "UTC" {
		t.Fatalf("new task timezone = %+v err=%v", newTask, err)
	}

	// Switching back to Asia/Singapore recalculates calendar next_run_at to 16:00 UTC (00:00 SGT).
	sg := "Asia/Singapore"
	if _, err := s.UpdateSettings(ctx, UpdateSchedulerSettingsRequest{Timezone: &sg}); err != nil {
		t.Fatal(err)
	}
	calTask, err = s.GetTask(ctx, "tz_calendar_test")
	if err != nil || calTask.Timezone != "Asia/Singapore" || calTask.NextRunAt == nil {
		t.Fatalf("calendar task after Asia/Singapore update: %+v err=%v", calTask, err)
	}
	if calTask.NextRunAt.UTC().Hour() != 16 || calTask.NextRunAt.UTC().Minute() != 0 {
		t.Fatalf("expected next run at 16:00 UTC (00:00 SGT), got %s", calTask.NextRunAt.UTC().Format(time.RFC3339))
	}
}
