package eventkit

// CaptureEventAuthorizationsSQL executes the frozen snapshot routine. The composition
// root invokes it because the routine updates both the event outbox and cross-space authorizations.
const CaptureEventAuthorizationsSQL = `SELECT capture_cross_space_event_authorizations($1, $2,
    $3::jsonb #>> '{data,sourceProjectId}', $3::jsonb #>> '{data,targetProjectId}')`
