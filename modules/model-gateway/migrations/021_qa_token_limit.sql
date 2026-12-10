ALTER TABLE fee_budget_policy ADD COLUMN qa_token_limit_json TEXT;
CREATE INDEX gateway_usage_attempt_hash ON invocation_usage(attempt_id, usage_hash);
