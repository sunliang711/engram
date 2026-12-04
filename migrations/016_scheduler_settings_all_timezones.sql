-- Allow any valid IANA timezone in scheduler_settings instead of restricting to UTC and Asia/Singapore.
DO $$
DECLARE
    con_name TEXT;
BEGIN
    FOR con_name IN
        SELECT conname
        FROM pg_constraint
        WHERE conrelid = 'scheduler_settings'::regclass
          AND contype = 'c'
    LOOP
        EXECUTE format('ALTER TABLE scheduler_settings DROP CONSTRAINT %I', con_name);
    END LOOP;
END $$;

ALTER TABLE scheduler_settings
    ADD CONSTRAINT scheduler_settings_timezone_nonempty CHECK (btrim(timezone) <> '' AND timezone <> 'Local');
