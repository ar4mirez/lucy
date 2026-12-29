-- Bound resource policy queries to the usage records of the active allowance windows.
CREATE INDEX events_usage_window ON events (occurred_at, stream)
    WHERE type = 'run.event' AND json_extract(payload, '$.kind') = 'usage';

CREATE INDEX events_recent_resource_decisions ON events (seq)
    WHERE type = 'resource.decision';
