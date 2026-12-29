CREATE TABLE IF NOT EXISTS rag_evaluation_samples (
  tenant_id BIGINT NOT NULL,
  run_id TEXT NOT NULL,
  question_index INTEGER NOT NULL,
  payload TEXT NOT NULL,
  PRIMARY KEY (tenant_id, run_id, question_index)
);
