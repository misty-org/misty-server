-- +goose Up
SELECT set_config('app.rls_mode','service',true);
-- Reuse the existing unique personal domain. No Space or membership is synthesized.
-- +goose StatementBegin
CREATE FUNCTION misty_personal_domain_on_signup() RETURNS trigger LANGUAGE plpgsql
SET search_path = public, pg_temp
SET app.rls_mode = 'service'
AS $$
BEGIN
 INSERT INTO security_domains(id,kind,owner_user_id)
 VALUES ('domain_'||gen_random_uuid()::text,'personal',NEW.id)
 ON CONFLICT(owner_user_id) WHERE kind='personal' DO NOTHING;
 RETURN NEW;
END
$$;
-- +goose StatementEnd
CREATE TRIGGER misty_provision_personal_domain AFTER INSERT ON users
FOR EACH ROW EXECUTE FUNCTION misty_personal_domain_on_signup();
INSERT INTO security_domains(id,kind,owner_user_id)
 SELECT 'domain_'||gen_random_uuid()::text,'personal',id FROM users
 ON CONFLICT(owner_user_id) WHERE kind='personal' DO NOTHING;

-- An empty account can still be physically removed. Domain dependants retain
-- the original restrictive FKs. Normal account purging anonymizes the user.
-- +goose StatementBegin
CREATE FUNCTION misty_drop_empty_personal_domain() RETURNS trigger LANGUAGE plpgsql
SET search_path = public, pg_temp
SET app.rls_mode = 'service'
AS $$
BEGIN
 DELETE FROM security_domains WHERE kind='personal' AND owner_user_id=OLD.id;
 RETURN OLD;
END
$$;
-- +goose StatementEnd
CREATE TRIGGER misty_drop_empty_domain BEFORE DELETE ON users
FOR EACH ROW EXECUTE FUNCTION misty_drop_empty_personal_domain();

CREATE TABLE personal_artifacts (
 id text PRIMARY KEY CHECK(id ~ '^art_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
 owner_id text NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
 name text NOT NULL CHECK(octet_length(name) BETWEEN 1 AND 255 AND name NOT IN ('.','..')
   AND strpos(name,'/')=0 AND strpos(name,chr(92))=0),
 mime text NOT NULL CHECK(octet_length(mime) BETWEEN 3 AND 255),
 current_version bigint NOT NULL CHECK(current_version>0),
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(owner_id,id)
);
CREATE INDEX personal_artifacts_recent ON personal_artifacts(owner_id,updated_at DESC,id DESC);
CREATE TABLE personal_artifact_versions (
 owner_id text NOT NULL,
 artifact_id text NOT NULL,
 version bigint NOT NULL CHECK(version>0),
 byte_size bigint NOT NULL CHECK(byte_size>0),
 sha256 text NOT NULL CHECK(sha256 ~ '^[0-9a-f]{64}$'),
 blob_key text NOT NULL REFERENCES library_blobs(r2_object_key) ON UPDATE CASCADE ON DELETE RESTRICT,
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(artifact_id,version),
 FOREIGN KEY(owner_id,artifact_id) REFERENCES personal_artifacts(owner_id,id) ON DELETE CASCADE
);
CREATE INDEX personal_artifact_versions_blob ON personal_artifact_versions(blob_key);
CREATE INDEX personal_artifact_versions_usage ON personal_artifact_versions(owner_id) INCLUDE(byte_size);
CREATE TABLE library_copy_operations (
 actor_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 nonce uuid NOT NULL,
 fingerprint text NOT NULL,
 result_id text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(actor_id,nonce)
);
CREATE TABLE personal_library_grants (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 owner_id text NOT NULL,
 artifact_id text NOT NULL,
 recipient_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE CHECK(recipient_id<>owner_id),
 pinned_version bigint CHECK(pinned_version>0),
 created_at timestamptz NOT NULL DEFAULT now(),
 revoked_at timestamptz,
 FOREIGN KEY(owner_id,artifact_id) REFERENCES personal_artifacts(owner_id,id) ON DELETE CASCADE,
 FOREIGN KEY(artifact_id,pinned_version) REFERENCES personal_artifact_versions(artifact_id,version) ON DELETE CASCADE
);
CREATE INDEX personal_library_recipients ON personal_library_grants(recipient_id,created_at DESC) WHERE revoked_at IS NULL;
CREATE INDEX personal_library_issued ON personal_library_grants(owner_id,artifact_id);
CREATE UNIQUE INDEX personal_library_active_grant ON personal_library_grants(artifact_id,recipient_id,COALESCE(pinned_version,0)) WHERE revoked_at IS NULL;
ALTER TABLE personal_artifacts ENABLE ROW LEVEL SECURITY;
ALTER TABLE personal_artifacts FORCE ROW LEVEL SECURITY;
CREATE POLICY personal_artifacts_service ON personal_artifacts FOR ALL USING (misty_rls_is_service()) WITH CHECK(misty_rls_is_service());
ALTER TABLE personal_artifact_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE personal_artifact_versions FORCE ROW LEVEL SECURITY;
CREATE POLICY personal_artifact_versions_service ON personal_artifact_versions FOR ALL USING (misty_rls_is_service()) WITH CHECK(misty_rls_is_service());
ALTER TABLE library_copy_operations ENABLE ROW LEVEL SECURITY;
ALTER TABLE library_copy_operations FORCE ROW LEVEL SECURITY;
CREATE POLICY library_copy_operations_service ON library_copy_operations FOR ALL USING (misty_rls_is_service()) WITH CHECK(misty_rls_is_service());
ALTER TABLE personal_library_grants ENABLE ROW LEVEL SECURITY;
ALTER TABLE personal_library_grants FORCE ROW LEVEL SECURITY;
CREATE POLICY personal_library_grants_service ON personal_library_grants FOR ALL USING (misty_rls_is_service()) WITH CHECK(misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS(SELECT FROM pg_roles WHERE rolname='misty_app') THEN
   GRANT SELECT,INSERT,UPDATE,DELETE ON personal_artifacts, personal_artifact_versions,
     library_copy_operations, personal_library_grants TO misty_app;
 END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode','service',true);
-- Roll back writes by disabling the surface. Never discard saved items or reuse a nonce.
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS(SELECT FROM personal_artifacts) OR EXISTS(SELECT FROM library_copy_operations) THEN
   RAISE EXCEPTION 'Personal library data exists. Disable writes instead.';
 END IF;
END $$;
-- +goose StatementEnd
DROP TABLE personal_library_grants, library_copy_operations, personal_artifact_versions, personal_artifacts;
DROP TRIGGER misty_drop_empty_domain ON users;
DROP FUNCTION misty_drop_empty_personal_domain();
DROP TRIGGER misty_provision_personal_domain ON users;
DROP FUNCTION misty_personal_domain_on_signup();
