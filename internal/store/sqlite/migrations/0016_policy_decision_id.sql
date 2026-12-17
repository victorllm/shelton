-- Schema version 16: link tool audit rows to the canonical policy decision.
ALTER TABLE tool_audit ADD COLUMN decision_id TEXT;
CREATE INDEX tool_audit_decision_idx ON tool_audit(decision_id);
