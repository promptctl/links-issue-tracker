-- +goose Up
-- A ticket holds one status: a name from the workspace's status set, each name
-- in one category (not started, active, finished). Until now a ticket held
-- open, in_progress or closed, and a started ticket's phase (plan, impl,
-- review, merge) lived only in its history, as `phase` events. Every phase is
-- a status of the default set, so each ticket in progress takes the status its
-- phase history puts it in, and history is rewritten to hold one status and no
-- phase: a phase event becomes a `move` between statuses. The column is
-- renamed status_name, and a ticket other than an epic may hold no status,
-- which reads as not started. model.Export.UpgradeNamedStatuses states the same
-- carry for an export decoded in Go; the two must give one answer.
--
-- This Up sets no min_writer_schema and needs none: a released lit checks that
-- every baseline column is present before it touches a store, and
-- issues.status is gone, so it refuses the store and names `lit upgrade`.
--
-- The status CHECK is found by what it constrains, not by name: a store
-- created before goose declared it inline and unnamed. None, or more than
-- one, fails the PREPARE and the migration with it.
-- +goose StatementBegin
SET @drop_issues_status_check = (
  SELECT CONCAT('ALTER TABLE issues DROP CONSTRAINT `', tc.constraint_name, '`')
  FROM information_schema.table_constraints tc
  JOIN information_schema.check_constraints cc
    ON cc.constraint_schema = tc.table_schema AND cc.constraint_name = tc.constraint_name
  WHERE tc.table_schema = DATABASE() AND tc.table_name = 'issues' AND tc.constraint_type = 'CHECK'
    AND cc.check_clause LIKE '%status%'
);
-- +goose StatementEnd
-- +goose StatementBegin
PREPARE drop_issues_status_check FROM @drop_issues_status_check;
-- +goose StatementEnd
-- +goose StatementBegin
EXECUTE drop_issues_status_check;
-- +goose StatementEnd
-- +goose StatementBegin
DEALLOCATE PREPARE drop_issues_status_check;
-- +goose StatementEnd
-- +goose StatementBegin
DROP INDEX idx_issues_status_priority ON issues;
-- +goose StatementEnd
-- A rename, not an add, copy and drop: the column keeps its place, which the
-- Down's exact shape depends on.
-- +goose StatementBegin
ALTER TABLE issues RENAME COLUMN status TO status_name;
-- +goose StatementEnd
-- Placement. A ticket in progress takes the phase of the newest event in its
-- history that set one; with none, it is in plan, where a start put it. A
-- status move into in_progress set plan; a phase event set the phase its
-- phase change names, and one outside the four that ever existed reads as
-- plan. Newest is model.EventOrdering: by instant, then by id. An instant is
-- stored as trimmed RFC3339Nano text, which does not sort as text ('...05.5Z'
-- sorts before '...05Z'), and history from before goose can carry an offset,
-- so each event's order is a key built from its text: the instant in UTC with
-- the fraction padded to nine digits, then the id. The keys are fixed width
-- up to the id, so they sort as the ordering does, and the id makes each
-- unique. The newest setter is picked through grouped CTEs, joined back by
-- that key: this engine skips rows on a correlated scalar equality in an
-- UPDATE. One single-table UPDATE per phase, then plan for the rest. These
-- read the markers the history rewrite below destroys, so they run first.
-- +goose StatementBegin
UPDATE issues SET status_name = 'impl'
WHERE status_name = 'in_progress' AND issue_type <> 'epic' AND id IN (
  WITH setters (issue_id, ord, phase) AS (
    SELECT e.issue_id, CONCAT(DATE_FORMAT(DATE_SUB(STR_TO_DATE(LEFT(e.created_at, 19), '%Y-%m-%dT%H:%i:%s'), INTERVAL IF(RIGHT(e.created_at, 1) = 'Z', 0, IF(SUBSTRING(e.created_at, -6, 1) = '-', -1, 1) * (CAST(SUBSTRING(e.created_at, -5, 2) AS SIGNED) * 60 + CAST(RIGHT(e.created_at, 2) AS SIGNED))) MINUTE), '%Y-%m-%d %H:%i:%s'), '.', RPAD(IF(SUBSTRING(e.created_at, 20, 1) = '.', SUBSTRING(e.created_at, 21, CHAR_LENGTH(e.created_at) - IF(RIGHT(e.created_at, 1) = 'Z', 21, 26)), ''), 9, '0'), ' ', e.id),
      CASE WHEN p.event_id IS NULL OR p.to_value NOT IN ('plan','impl','review','merge') THEN 'plan' ELSE p.to_value END
    FROM issue_events e
    LEFT JOIN issue_event_changes p ON p.event_id = e.id AND p.field = 'phase' AND e.action = 'phase'
    LEFT JOIN issue_event_changes s ON s.event_id = e.id AND s.field = 'status' AND s.to_value = 'in_progress'
    WHERE p.event_id IS NOT NULL OR s.event_id IS NOT NULL
  ),
  newest (issue_id, ord) AS (SELECT issue_id, MAX(ord) FROM setters GROUP BY issue_id)
  SELECT n.issue_id FROM newest n JOIN setters s ON s.ord = n.ord WHERE s.phase = 'impl'
);
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issues SET status_name = 'review'
WHERE status_name = 'in_progress' AND issue_type <> 'epic' AND id IN (
  WITH setters (issue_id, ord, phase) AS (
    SELECT e.issue_id, CONCAT(DATE_FORMAT(DATE_SUB(STR_TO_DATE(LEFT(e.created_at, 19), '%Y-%m-%dT%H:%i:%s'), INTERVAL IF(RIGHT(e.created_at, 1) = 'Z', 0, IF(SUBSTRING(e.created_at, -6, 1) = '-', -1, 1) * (CAST(SUBSTRING(e.created_at, -5, 2) AS SIGNED) * 60 + CAST(RIGHT(e.created_at, 2) AS SIGNED))) MINUTE), '%Y-%m-%d %H:%i:%s'), '.', RPAD(IF(SUBSTRING(e.created_at, 20, 1) = '.', SUBSTRING(e.created_at, 21, CHAR_LENGTH(e.created_at) - IF(RIGHT(e.created_at, 1) = 'Z', 21, 26)), ''), 9, '0'), ' ', e.id),
      CASE WHEN p.event_id IS NULL OR p.to_value NOT IN ('plan','impl','review','merge') THEN 'plan' ELSE p.to_value END
    FROM issue_events e
    LEFT JOIN issue_event_changes p ON p.event_id = e.id AND p.field = 'phase' AND e.action = 'phase'
    LEFT JOIN issue_event_changes s ON s.event_id = e.id AND s.field = 'status' AND s.to_value = 'in_progress'
    WHERE p.event_id IS NOT NULL OR s.event_id IS NOT NULL
  ),
  newest (issue_id, ord) AS (SELECT issue_id, MAX(ord) FROM setters GROUP BY issue_id)
  SELECT n.issue_id FROM newest n JOIN setters s ON s.ord = n.ord WHERE s.phase = 'review'
);
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issues SET status_name = 'merge'
WHERE status_name = 'in_progress' AND issue_type <> 'epic' AND id IN (
  WITH setters (issue_id, ord, phase) AS (
    SELECT e.issue_id, CONCAT(DATE_FORMAT(DATE_SUB(STR_TO_DATE(LEFT(e.created_at, 19), '%Y-%m-%dT%H:%i:%s'), INTERVAL IF(RIGHT(e.created_at, 1) = 'Z', 0, IF(SUBSTRING(e.created_at, -6, 1) = '-', -1, 1) * (CAST(SUBSTRING(e.created_at, -5, 2) AS SIGNED) * 60 + CAST(RIGHT(e.created_at, 2) AS SIGNED))) MINUTE), '%Y-%m-%d %H:%i:%s'), '.', RPAD(IF(SUBSTRING(e.created_at, 20, 1) = '.', SUBSTRING(e.created_at, 21, CHAR_LENGTH(e.created_at) - IF(RIGHT(e.created_at, 1) = 'Z', 21, 26)), ''), 9, '0'), ' ', e.id),
      CASE WHEN p.event_id IS NULL OR p.to_value NOT IN ('plan','impl','review','merge') THEN 'plan' ELSE p.to_value END
    FROM issue_events e
    LEFT JOIN issue_event_changes p ON p.event_id = e.id AND p.field = 'phase' AND e.action = 'phase'
    LEFT JOIN issue_event_changes s ON s.event_id = e.id AND s.field = 'status' AND s.to_value = 'in_progress'
    WHERE p.event_id IS NOT NULL OR s.event_id IS NOT NULL
  ),
  newest (issue_id, ord) AS (SELECT issue_id, MAX(ord) FROM setters GROUP BY issue_id)
  SELECT n.issue_id FROM newest n JOIN setters s ON s.ord = n.ord WHERE s.phase = 'merge'
);
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issues SET status_name = 'plan' WHERE status_name = 'in_progress' AND issue_type <> 'epic';
-- +goose StatementEnd
-- History. A status change out of in_progress left the phase in force just
-- before it: the newest setter of the same ticket strictly before that event,
-- by the same order, else plan.
-- +goose StatementBegin
UPDATE issue_event_changes SET from_value = 'impl'
WHERE field = 'status' AND from_value = 'in_progress' AND event_id IN (
  WITH setters (issue_id, ord, phase) AS (
    SELECT e.issue_id, CONCAT(DATE_FORMAT(DATE_SUB(STR_TO_DATE(LEFT(e.created_at, 19), '%Y-%m-%dT%H:%i:%s'), INTERVAL IF(RIGHT(e.created_at, 1) = 'Z', 0, IF(SUBSTRING(e.created_at, -6, 1) = '-', -1, 1) * (CAST(SUBSTRING(e.created_at, -5, 2) AS SIGNED) * 60 + CAST(RIGHT(e.created_at, 2) AS SIGNED))) MINUTE), '%Y-%m-%d %H:%i:%s'), '.', RPAD(IF(SUBSTRING(e.created_at, 20, 1) = '.', SUBSTRING(e.created_at, 21, CHAR_LENGTH(e.created_at) - IF(RIGHT(e.created_at, 1) = 'Z', 21, 26)), ''), 9, '0'), ' ', e.id),
      CASE WHEN p.event_id IS NULL OR p.to_value NOT IN ('plan','impl','review','merge') THEN 'plan' ELSE p.to_value END
    FROM issue_events e
    LEFT JOIN issue_event_changes p ON p.event_id = e.id AND p.field = 'phase' AND e.action = 'phase'
    LEFT JOIN issue_event_changes s ON s.event_id = e.id AND s.field = 'status' AND s.to_value = 'in_progress'
    WHERE p.event_id IS NOT NULL OR s.event_id IS NOT NULL
  ),
  targets (event_id, issue_id, ord) AS (
    SELECT e.id, e.issue_id, CONCAT(DATE_FORMAT(DATE_SUB(STR_TO_DATE(LEFT(e.created_at, 19), '%Y-%m-%dT%H:%i:%s'), INTERVAL IF(RIGHT(e.created_at, 1) = 'Z', 0, IF(SUBSTRING(e.created_at, -6, 1) = '-', -1, 1) * (CAST(SUBSTRING(e.created_at, -5, 2) AS SIGNED) * 60 + CAST(RIGHT(e.created_at, 2) AS SIGNED))) MINUTE), '%Y-%m-%d %H:%i:%s'), '.', RPAD(IF(SUBSTRING(e.created_at, 20, 1) = '.', SUBSTRING(e.created_at, 21, CHAR_LENGTH(e.created_at) - IF(RIGHT(e.created_at, 1) = 'Z', 21, 26)), ''), 9, '0'), ' ', e.id)
    FROM issue_events e JOIN issue_event_changes c ON c.event_id = e.id
    WHERE c.field = 'status' AND c.from_value = 'in_progress'
  ),
  prior (event_id, ord) AS (
    SELECT t.event_id, MAX(s.ord) FROM targets t JOIN setters s ON s.issue_id = t.issue_id AND s.ord < t.ord GROUP BY t.event_id
  )
  SELECT p.event_id FROM prior p JOIN setters s ON s.ord = p.ord WHERE s.phase = 'impl'
);
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issue_event_changes SET from_value = 'review'
WHERE field = 'status' AND from_value = 'in_progress' AND event_id IN (
  WITH setters (issue_id, ord, phase) AS (
    SELECT e.issue_id, CONCAT(DATE_FORMAT(DATE_SUB(STR_TO_DATE(LEFT(e.created_at, 19), '%Y-%m-%dT%H:%i:%s'), INTERVAL IF(RIGHT(e.created_at, 1) = 'Z', 0, IF(SUBSTRING(e.created_at, -6, 1) = '-', -1, 1) * (CAST(SUBSTRING(e.created_at, -5, 2) AS SIGNED) * 60 + CAST(RIGHT(e.created_at, 2) AS SIGNED))) MINUTE), '%Y-%m-%d %H:%i:%s'), '.', RPAD(IF(SUBSTRING(e.created_at, 20, 1) = '.', SUBSTRING(e.created_at, 21, CHAR_LENGTH(e.created_at) - IF(RIGHT(e.created_at, 1) = 'Z', 21, 26)), ''), 9, '0'), ' ', e.id),
      CASE WHEN p.event_id IS NULL OR p.to_value NOT IN ('plan','impl','review','merge') THEN 'plan' ELSE p.to_value END
    FROM issue_events e
    LEFT JOIN issue_event_changes p ON p.event_id = e.id AND p.field = 'phase' AND e.action = 'phase'
    LEFT JOIN issue_event_changes s ON s.event_id = e.id AND s.field = 'status' AND s.to_value = 'in_progress'
    WHERE p.event_id IS NOT NULL OR s.event_id IS NOT NULL
  ),
  targets (event_id, issue_id, ord) AS (
    SELECT e.id, e.issue_id, CONCAT(DATE_FORMAT(DATE_SUB(STR_TO_DATE(LEFT(e.created_at, 19), '%Y-%m-%dT%H:%i:%s'), INTERVAL IF(RIGHT(e.created_at, 1) = 'Z', 0, IF(SUBSTRING(e.created_at, -6, 1) = '-', -1, 1) * (CAST(SUBSTRING(e.created_at, -5, 2) AS SIGNED) * 60 + CAST(RIGHT(e.created_at, 2) AS SIGNED))) MINUTE), '%Y-%m-%d %H:%i:%s'), '.', RPAD(IF(SUBSTRING(e.created_at, 20, 1) = '.', SUBSTRING(e.created_at, 21, CHAR_LENGTH(e.created_at) - IF(RIGHT(e.created_at, 1) = 'Z', 21, 26)), ''), 9, '0'), ' ', e.id)
    FROM issue_events e JOIN issue_event_changes c ON c.event_id = e.id
    WHERE c.field = 'status' AND c.from_value = 'in_progress'
  ),
  prior (event_id, ord) AS (
    SELECT t.event_id, MAX(s.ord) FROM targets t JOIN setters s ON s.issue_id = t.issue_id AND s.ord < t.ord GROUP BY t.event_id
  )
  SELECT p.event_id FROM prior p JOIN setters s ON s.ord = p.ord WHERE s.phase = 'review'
);
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issue_event_changes SET from_value = 'merge'
WHERE field = 'status' AND from_value = 'in_progress' AND event_id IN (
  WITH setters (issue_id, ord, phase) AS (
    SELECT e.issue_id, CONCAT(DATE_FORMAT(DATE_SUB(STR_TO_DATE(LEFT(e.created_at, 19), '%Y-%m-%dT%H:%i:%s'), INTERVAL IF(RIGHT(e.created_at, 1) = 'Z', 0, IF(SUBSTRING(e.created_at, -6, 1) = '-', -1, 1) * (CAST(SUBSTRING(e.created_at, -5, 2) AS SIGNED) * 60 + CAST(RIGHT(e.created_at, 2) AS SIGNED))) MINUTE), '%Y-%m-%d %H:%i:%s'), '.', RPAD(IF(SUBSTRING(e.created_at, 20, 1) = '.', SUBSTRING(e.created_at, 21, CHAR_LENGTH(e.created_at) - IF(RIGHT(e.created_at, 1) = 'Z', 21, 26)), ''), 9, '0'), ' ', e.id),
      CASE WHEN p.event_id IS NULL OR p.to_value NOT IN ('plan','impl','review','merge') THEN 'plan' ELSE p.to_value END
    FROM issue_events e
    LEFT JOIN issue_event_changes p ON p.event_id = e.id AND p.field = 'phase' AND e.action = 'phase'
    LEFT JOIN issue_event_changes s ON s.event_id = e.id AND s.field = 'status' AND s.to_value = 'in_progress'
    WHERE p.event_id IS NOT NULL OR s.event_id IS NOT NULL
  ),
  targets (event_id, issue_id, ord) AS (
    SELECT e.id, e.issue_id, CONCAT(DATE_FORMAT(DATE_SUB(STR_TO_DATE(LEFT(e.created_at, 19), '%Y-%m-%dT%H:%i:%s'), INTERVAL IF(RIGHT(e.created_at, 1) = 'Z', 0, IF(SUBSTRING(e.created_at, -6, 1) = '-', -1, 1) * (CAST(SUBSTRING(e.created_at, -5, 2) AS SIGNED) * 60 + CAST(RIGHT(e.created_at, 2) AS SIGNED))) MINUTE), '%Y-%m-%d %H:%i:%s'), '.', RPAD(IF(SUBSTRING(e.created_at, 20, 1) = '.', SUBSTRING(e.created_at, 21, CHAR_LENGTH(e.created_at) - IF(RIGHT(e.created_at, 1) = 'Z', 21, 26)), ''), 9, '0'), ' ', e.id)
    FROM issue_events e JOIN issue_event_changes c ON c.event_id = e.id
    WHERE c.field = 'status' AND c.from_value = 'in_progress'
  ),
  prior (event_id, ord) AS (
    SELECT t.event_id, MAX(s.ord) FROM targets t JOIN setters s ON s.issue_id = t.issue_id AND s.ord < t.ord GROUP BY t.event_id
  )
  SELECT p.event_id FROM prior p JOIN setters s ON s.ord = p.ord WHERE s.phase = 'merge'
);
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issue_event_changes SET from_value = 'plan' WHERE field = 'status' AND from_value = 'in_progress';
-- +goose StatementEnd
-- A status change into in_progress entered plan.
-- +goose StatementBegin
UPDATE issue_event_changes SET to_value = 'plan' WHERE field = 'status' AND to_value = 'in_progress';
-- +goose StatementEnd
-- A phase event is a move between statuses, its phase change a status change.
-- +goose StatementBegin
UPDATE issue_event_changes SET field = 'status' WHERE field = 'phase' AND event_id IN (SELECT e.id FROM issue_events e WHERE e.action = 'phase');
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issue_events SET action = 'move' WHERE action = 'phase';
-- +goose StatementEnd
-- Which names a ticket may hold is the workspace's status set, a config the
-- store does not parse, so the CHECK holds only what is true of every set: an
-- epic holds no status.
-- +goose StatementBegin
ALTER TABLE issues ADD CONSTRAINT issues_status_name_check CHECK (issue_type NOT IN ('epic') OR status_name IS NULL);
-- +goose StatementEnd
-- +goose StatementBegin
CREATE INDEX idx_issues_status_name_priority ON issues(status_name, priority, updated_at);
-- +goose StatementEnd

-- +goose Down
-- What the Down cannot give back from what it leaves is stashed first: every
-- ticket's status name but open and closed, and the history status changes it
-- folds onto in_progress. The next Up's replay (migrations.Restores) writes
-- them back over what that Up rederives.
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS schema_stash (
  table_name VARCHAR(64) NOT NULL,
  row_key VARCHAR(767) NOT NULL,
  column_name VARCHAR(64) NOT NULL,
  value JSON NOT NULL,
  PRIMARY KEY (table_name, row_key, column_name)
);
-- +goose StatementEnd
-- +goose StatementBegin
DELETE FROM schema_stash WHERE table_name = 'issues' AND column_name = 'status_name';
-- +goose StatementEnd
-- +goose StatementBegin
DELETE FROM schema_stash WHERE table_name = 'issues' AND column_name = 'status_name#image';
-- +goose StatementEnd
-- +goose StatementBegin
REPLACE INTO schema_stash (table_name, row_key, column_name, value) SELECT 'issues', CAST(t.id AS CHAR), 'status_name', JSON_ARRAY(SUBSTRING(t.status_name, 1)) FROM issues t WHERE t.issue_type <> 'epic' AND (t.status_name IS NULL OR t.status_name NOT IN ('open','closed'));
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS schema_stash (
  table_name VARCHAR(64) NOT NULL,
  row_key VARCHAR(767) NOT NULL,
  column_name VARCHAR(64) NOT NULL,
  value JSON NOT NULL,
  PRIMARY KEY (table_name, row_key, column_name)
);
-- +goose StatementEnd
-- +goose StatementBegin
DELETE FROM schema_stash WHERE table_name = 'issue_event_changes' AND column_name = '*status';
-- +goose StatementEnd
-- +goose StatementBegin
DELETE FROM schema_stash WHERE table_name = 'issue_event_changes' AND column_name = '*status#image';
-- +goose StatementEnd
-- +goose StatementBegin
REPLACE INTO schema_stash (table_name, row_key, column_name, value) SELECT 'issue_event_changes', CONCAT_WS(CHAR(31), CAST(t.event_id AS CHAR), CAST(t.field AS CHAR)), '*status', JSON_ARRAY(SUBSTRING(t.event_id, 1), SUBSTRING(t.field, 1), SUBSTRING(t.from_value, 1), SUBSTRING(t.to_value, 1)) FROM issue_event_changes t WHERE t.field = 'status' AND (t.from_value IN ('in_progress','plan','impl','review','merge') OR t.to_value IN ('in_progress','plan','impl','review','merge')) AND t.event_id NOT IN (SELECT v.id FROM issue_events v WHERE v.action = 'move');
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE issues DROP CONSTRAINT issues_status_name_check;
-- +goose StatementEnd
-- +goose StatementBegin
DROP INDEX idx_issues_status_name_priority ON issues;
-- +goose StatementEnd
-- A move is a phase event again, its status change a phase change.
-- +goose StatementBegin
UPDATE issue_event_changes SET field = 'phase' WHERE field = 'status' AND event_id IN (SELECT e.id FROM issue_events e WHERE e.action = 'move');
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issue_events SET action = 'phase' WHERE action = 'move';
-- +goose StatementEnd
-- Every phase a status change names was in_progress.
-- +goose StatementBegin
UPDATE issue_event_changes SET from_value = 'in_progress' WHERE field = 'status' AND from_value IN ('plan','impl','review','merge');
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issue_event_changes SET to_value = 'in_progress' WHERE field = 'status' AND to_value IN ('plan','impl','review','merge');
-- +goose StatementEnd
-- A ticket's status, onto the three the version below holds. Open and
-- closed stay. A ticket with no status has not started. Otherwise a close
-- time means finished, and in_progress or a phase of the default set means in
-- progress. A name only a custom set defines is read from the ticket's newest
-- start, done, close or reopen, by the Up's order: a start left it in
-- progress, a done or close finished it, and a reopen, or no such event, left
-- it open.
-- +goose StatementBegin
UPDATE issues SET status_name = 'open' WHERE issue_type <> 'epic' AND status_name IS NULL;
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issues SET status_name = 'closed' WHERE issue_type <> 'epic' AND status_name NOT IN ('open','closed') AND closed_at IS NOT NULL;
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issues SET status_name = 'in_progress' WHERE issue_type <> 'epic' AND status_name IN ('plan','impl','review','merge');
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issues SET status_name = 'in_progress'
WHERE issue_type <> 'epic' AND status_name NOT IN ('open','in_progress','closed') AND id IN (
  WITH lived (issue_id, ord, action) AS (
    SELECT e.issue_id, CONCAT(DATE_FORMAT(DATE_SUB(STR_TO_DATE(LEFT(e.created_at, 19), '%Y-%m-%dT%H:%i:%s'), INTERVAL IF(RIGHT(e.created_at, 1) = 'Z', 0, IF(SUBSTRING(e.created_at, -6, 1) = '-', -1, 1) * (CAST(SUBSTRING(e.created_at, -5, 2) AS SIGNED) * 60 + CAST(RIGHT(e.created_at, 2) AS SIGNED))) MINUTE), '%Y-%m-%d %H:%i:%s'), '.', RPAD(IF(SUBSTRING(e.created_at, 20, 1) = '.', SUBSTRING(e.created_at, 21, CHAR_LENGTH(e.created_at) - IF(RIGHT(e.created_at, 1) = 'Z', 21, 26)), ''), 9, '0'), ' ', e.id), e.action
    FROM issue_events e WHERE e.action IN ('start','done','close','reopen')
  ),
  newest (issue_id, ord) AS (SELECT issue_id, MAX(ord) FROM lived GROUP BY issue_id)
  SELECT n.issue_id FROM newest n JOIN lived l ON l.ord = n.ord WHERE l.action IN ('start')
);
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issues SET status_name = 'closed'
WHERE issue_type <> 'epic' AND status_name NOT IN ('open','in_progress','closed') AND id IN (
  WITH lived (issue_id, ord, action) AS (
    SELECT e.issue_id, CONCAT(DATE_FORMAT(DATE_SUB(STR_TO_DATE(LEFT(e.created_at, 19), '%Y-%m-%dT%H:%i:%s'), INTERVAL IF(RIGHT(e.created_at, 1) = 'Z', 0, IF(SUBSTRING(e.created_at, -6, 1) = '-', -1, 1) * (CAST(SUBSTRING(e.created_at, -5, 2) AS SIGNED) * 60 + CAST(RIGHT(e.created_at, 2) AS SIGNED))) MINUTE), '%Y-%m-%d %H:%i:%s'), '.', RPAD(IF(SUBSTRING(e.created_at, 20, 1) = '.', SUBSTRING(e.created_at, 21, CHAR_LENGTH(e.created_at) - IF(RIGHT(e.created_at, 1) = 'Z', 21, 26)), ''), 9, '0'), ' ', e.id), e.action
    FROM issue_events e WHERE e.action IN ('start','done','close','reopen')
  ),
  newest (issue_id, ord) AS (SELECT issue_id, MAX(ord) FROM lived GROUP BY issue_id)
  SELECT n.issue_id FROM newest n JOIN lived l ON l.ord = n.ord WHERE l.action IN ('done','close')
);
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issues SET status_name = 'open' WHERE issue_type <> 'epic' AND status_name NOT IN ('open','in_progress','closed');
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE issues RENAME COLUMN status_name TO status;
-- +goose StatementEnd
-- SHOW CREATE TABLE lists a table's checks in the order they were added, so
-- the version below's order comes back only by dropping every check and adding
-- the five again in it.
-- +goose StatementBegin
SET @drop_issues_checks = (
  SELECT CONCAT('ALTER TABLE issues ', GROUP_CONCAT(CONCAT('DROP CONSTRAINT `', tc.constraint_name, '`') SEPARATOR ', '))
  FROM information_schema.table_constraints tc
  WHERE tc.table_schema = DATABASE() AND tc.table_name = 'issues' AND tc.constraint_type = 'CHECK'
);
-- +goose StatementEnd
-- +goose StatementBegin
PREPARE drop_issues_checks FROM @drop_issues_checks;
-- +goose StatementEnd
-- +goose StatementBegin
EXECUTE drop_issues_checks;
-- +goose StatementEnd
-- +goose StatementBegin
DEALLOCATE PREPARE drop_issues_checks;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE issues ADD CONSTRAINT issues_status_check CHECK ((issue_type IN ('epic') AND status IS NULL) OR (issue_type NOT IN ('epic') AND status IS NOT NULL AND status IN ('open','in_progress','closed')));
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE issues ADD CONSTRAINT issues_priority_check CHECK (priority >= 0 AND priority <= 1);
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE issues ADD CONSTRAINT issues_type_check CHECK (issue_type IN ('task','feature','bug','chore','epic'));
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE issues ADD CONSTRAINT issues_resolution_check CHECK (resolution IS NULL OR resolution IN ('duplicate','superseded','obsolete','wontfix'));
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE issues ADD CONSTRAINT issues_redirect_target_check CHECK (redirect_target IS NULL OR resolution IN ('duplicate','superseded'));
-- +goose StatementEnd
-- +goose StatementBegin
CREATE INDEX idx_issues_status_priority ON issues(status, priority, updated_at);
-- +goose StatementEnd

-- +goose StatementBegin
REPLACE INTO schema_stash (table_name, row_key, column_name, value) SELECT 'issues', s.row_key, 'status_name#image', JSON_ARRAY(JSON_ARRAY((SELECT JSON_ARRAY(SUBSTRING(u.status, 1), SUBSTRING(u.closed_at, 1)) FROM issues u WHERE u.id = s.row_key), (SELECT GROUP_CONCAT(v.id ORDER BY v.id SEPARATOR ',') FROM issue_events v WHERE v.issue_id = s.row_key AND v.id IN (SELECT c.event_id FROM issue_event_changes c WHERE c.field IN ('status','phase'))))) FROM schema_stash s WHERE s.table_name = 'issues' AND s.column_name = 'status_name';
-- +goose StatementEnd
-- +goose StatementBegin
REPLACE INTO schema_stash (table_name, row_key, column_name, value) SELECT 'issue_event_changes', s.row_key, '*status#image', JSON_ARRAY((SELECT JSON_ARRAY(SUBSTRING(u.event_id, 1), SUBSTRING(u.field, 1), SUBSTRING(u.from_value, 1), SUBSTRING(u.to_value, 1)) FROM issue_event_changes u WHERE CONCAT_WS(CHAR(31), CAST(u.event_id AS CHAR), CAST(u.field AS CHAR)) = s.row_key)) FROM schema_stash s WHERE s.table_name = 'issue_event_changes' AND s.column_name = '*status';
-- +goose StatementEnd
