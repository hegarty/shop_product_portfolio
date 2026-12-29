-- The model a re-extraction was requested with (ADR 0009 amendment
-- 2026-12-29). NULL: the worker's default model.
ALTER TABLE document_jobs ADD COLUMN model_id TEXT CHECK (model_id IS NULL OR model_id <> '');
