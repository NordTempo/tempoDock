-- A service's events keep the names their target had when they happened, so
-- after its project or environment is renamed they are found by the stable
-- environment ID and the "/service" end of "project/environment/service".
-- Targets without a service ("project/environment") have no slash there.
DROP INDEX audit_events_target;
CREATE INDEX audit_events_target ON audit_events
    (environment_id, substr(substr(target, instr(target, '/') + 1), instr(substr(target, instr(target, '/') + 1), '/')), id);

DROP INDEX audit_events_data_query;
CREATE INDEX audit_events_data_query ON audit_events
    (environment_id, substr(substr(target, instr(target, '/') + 1), instr(substr(target, instr(target, '/') + 1), '/')), user_id, token_id, id)
    WHERE action = 'data.query';
