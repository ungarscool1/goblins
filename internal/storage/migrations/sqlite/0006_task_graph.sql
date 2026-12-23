-- Which tasks wait for which, whatever the reason.
CREATE TABLE task_waits (
  task_id TEXT NOT NULL REFERENCES tasks (id),
  waits_for TEXT NOT NULL REFERENCES tasks (id),
  PRIMARY KEY (task_id, waits_for)
);
CREATE INDEX task_waits_for ON task_waits (waits_for);
-- What unfinished tasks are changing.
CREATE TABLE area_claims (
  task_id TEXT PRIMARY KEY REFERENCES tasks (id),
  repository TEXT NOT NULL,
  areas TEXT NOT NULL
);
CREATE INDEX area_claims_repository ON area_claims (repository);
-- When an agent last started for each project, so that they take turns.
CREATE TABLE project_turns (
  project TEXT PRIMARY KEY,
  served_at INTEGER NOT NULL
);
