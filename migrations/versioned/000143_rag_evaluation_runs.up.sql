CREATE TABLE IF NOT EXISTS rag_evaluation_runs (
  id TEXT PRIMARY KEY,
  tenant_id BIGINT NOT NULL,
  started_at TIMESTAMPTZ NOT NULL,
  payload TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_rag_evaluation_runs_tenant_started
  ON rag_evaluation_runs (tenant_id, started_at DESC, id DESC);
CREATE TABLE IF NOT EXISTS rag_evaluation_datasets (
  id TEXT PRIMARY KEY,
  tenant_id BIGINT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  payload TEXT NOT NULL
);
