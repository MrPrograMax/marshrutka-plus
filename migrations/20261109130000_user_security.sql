-- +goose Up
ALTER TABLE users ADD COLUMN security_version bigint NOT NULL DEFAULT 0;

-- +goose StatementBegin
CREATE FUNCTION advance_user_security() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.password_hash IS DISTINCT FROM OLD.password_hash
       OR NEW.active IS DISTINCT FROM OLD.active OR NEW.role IS DISTINCT FROM OLD.role THEN
        NEW.security_version := OLD.security_version + 1;
    END IF;
    NEW.updated_at := greatest(clock_timestamp(), OLD.updated_at + interval '1 microsecond');
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER user_security BEFORE UPDATE ON users FOR EACH ROW EXECUTE FUNCTION advance_user_security();

-- +goose StatementBegin
CREATE FUNCTION record_user_audit() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    old_data jsonb;
    new_data jsonb;
    operation_name text := TG_OP;
BEGIN
    IF TG_OP='UPDATE' THEN
        old_data := to_jsonb(OLD) - 'password_hash' - 'updated_at' - 'security_version';
        IF NEW.password_hash IS DISTINCT FROM OLD.password_hash THEN operation_name := 'PASSWORD_RESET'; END IF;
    END IF;
    new_data := to_jsonb(NEW) - 'password_hash' - 'updated_at' - 'security_version';
    IF old_data IS NOT DISTINCT FROM new_data AND operation_name <> 'PASSWORD_RESET' THEN RETURN NULL; END IF;
    INSERT INTO audit_events(entity_type,entity_id,actor_id,operation,before_data,after_data)
    VALUES('users',NEW.id,nullif(current_setting('app.actor_id',true),'')::bigint,operation_name,old_data,new_data);
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER users_audit AFTER INSERT OR UPDATE ON users FOR EACH ROW EXECUTE FUNCTION record_user_audit();

-- +goose Down
DROP TRIGGER users_audit ON users;
DROP FUNCTION record_user_audit();
DROP TRIGGER user_security ON users;
DROP FUNCTION advance_user_security();
ALTER TABLE users DROP COLUMN security_version;
