-- deferred_at: the relay gave up waiting and told the agent to stop;
-- delivered_at: the answer has been handed to a resumed step.
ALTER TABLE questions ADD COLUMN deferred_at TEXT;
ALTER TABLE questions ADD COLUMN delivered_at TEXT;
