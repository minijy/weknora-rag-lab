CREATE TABLE IF NOT EXISTS rag_answer_reviews (
 id VARCHAR(36) PRIMARY KEY,
 tenant_id BIGINT NOT NULL,
 session_id VARCHAR(36) NOT NULL,
 message_id VARCHAR(36) NOT NULL,
 surface VARCHAR(16) NOT NULL,
 reason VARCHAR(64) NOT NULL,
 status VARCHAR(16) NOT NULL DEFAULT 'pending',
 excerpt TEXT NOT NULL,
 payload TEXT NOT NULL,
 reviewer_id VARCHAR(36) NOT NULL DEFAULT '',
 decision_note TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMP NOT NULL,
 decided_at TIMESTAMP,
 UNIQUE (tenant_id, message_id, surface)
);
CREATE INDEX IF NOT EXISTS idx_rag_reviews_queue ON rag_answer_reviews(tenant_id, status, created_at);
