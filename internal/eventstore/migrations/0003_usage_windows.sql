-- Bound resource policy queries to the active allowance windows.
CREATE INDEX events_usage_window ON events (type, occurred_at)
    WHERE type = 'run.event';

CREATE INDEX events_recent_resource_decisions ON events (seq)
    WHERE type = 'resource.decision';
