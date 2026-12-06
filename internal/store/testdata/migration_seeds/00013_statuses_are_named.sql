-- Seed: a store valid at v13 (00013_statuses_are_named.sql), filling every table its Up or Down reads or rewrites.
-- The workspace applied a custom status set: not started backlog, open; active
-- doing, testing, in_progress, impl; finished shipped, closed.
REPLACE INTO meta (meta_key, meta_value) VALUES ('seed_marker', 'v13');
INSERT INTO issues (id, title, description, agent_prompt, status_name, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-epic', 'Seed epic', 'the container', NULL, NULL, 0, 'epic', 'core', '', '2026-01-01T00:00:00Z', '2026-01-02T00:00:00Z', NULL, NULL, NULL, 'a0', 'lane-X', NULL, NULL, NULL, '');
INSERT INTO issues (id, title, description, agent_prompt, status_name, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t1', 'Seed open task', '', 'do the thing', 'open', 0, 'task', 'core', 'alice', '2026-01-01T00:00:00Z', '2026-01-03T00:00:00Z', NULL, NULL, NULL, 'a1', 'lane-X', NULL, NULL, NULL, 'plan: seeded');
INSERT INTO issues (id, title, description, agent_prompt, status_name, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t2', 'Seed duplicate', '', NULL, 'closed', 0, 'bug', 'core', 'bob', '2026-01-01T00:00:00Z', '2026-01-03T00:00:00Z', '2026-01-04T00:00:00Z', NULL, NULL, 'a2', 'lane-X', 'duplicate', 'seed-t1', NULL, '');
-- An archived follow-up in a custom active status.
INSERT INTO issues (id, title, description, agent_prompt, status_name, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t3', 'Seed follow-up', '', NULL, 'doing', 0, 'chore', 'core', '', '2026-01-01T00:00:00Z', '2026-01-03T00:00:00Z', NULL, '2026-01-06T00:00:00Z', NULL, 'a3', 'lane-X', NULL, NULL, 'seed-t2', '');
-- A ticket a config apply carried off the status it removed, into the first
-- status of its category.
INSERT INTO issues (id, title, description, agent_prompt, status_name, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t4', 'Seed carried off', '', NULL, 'doing', 0, 'task', 'core', '', '2026-01-01T00:00:00Z', '2026-01-03T00:00:00Z', NULL, NULL, NULL, 'a4', 'lane-X', NULL, NULL, NULL, '');
-- A custom finished status, closed at a known instant.
INSERT INTO issues (id, title, description, agent_prompt, status_name, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t5', 'Seed shipped', '', NULL, 'shipped', 0, 'task', 'core', '', '2026-01-01T00:00:00Z', '2026-01-03T00:00:00Z', '2026-01-05T00:00:00Z', NULL, NULL, 'a5', 'lane-X', NULL, NULL, NULL, '');
-- A default active name and a custom status spelled as the legacy one.
INSERT INTO issues (id, title, description, agent_prompt, status_name, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t6', 'Seed impl', '', NULL, 'impl', 0, 'task', 'core', '', '2026-01-01T00:00:00Z', '2026-01-03T00:00:00Z', NULL, NULL, NULL, 'a6', 'lane-X', NULL, NULL, NULL, '');
INSERT INTO issues (id, title, description, agent_prompt, status_name, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t7', 'Seed named in_progress', '', NULL, 'in_progress', 0, 'task', 'core', '', '2026-01-01T00:00:00Z', '2026-01-03T00:00:00Z', NULL, NULL, NULL, 'a7', 'lane-X', NULL, NULL, NULL, '');
-- A custom not-started status, reopened after a start.
INSERT INTO issues (id, title, description, agent_prompt, status_name, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t8', 'Seed backlog', '', NULL, 'backlog', 0, 'task', 'core', '', '2026-01-01T00:00:00Z', '2026-01-03T00:00:00Z', NULL, NULL, NULL, 'a8', 'lane-X', NULL, NULL, NULL, '');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t1', 'seed-epic', 'parent-child', '2026-01-01T00:00:00Z', 'seed');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t2', 'seed-epic', 'parent-child', '2026-01-01T00:00:00Z', 'seed');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t3', 'seed-epic', 'parent-child', '2026-01-01T00:00:00Z', 'seed');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t4', 'seed-epic', 'parent-child', '2026-01-01T00:00:00Z', 'seed');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t5', 'seed-epic', 'parent-child', '2026-01-01T00:00:00Z', 'seed');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t6', 'seed-epic', 'parent-child', '2026-01-01T00:00:00Z', 'seed');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t7', 'seed-epic', 'parent-child', '2026-01-01T00:00:00Z', 'seed');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t8', 'seed-epic', 'parent-child', '2026-01-01T00:00:00Z', 'seed');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t3', 'seed-t1', 'blocked-by', '2026-01-05T00:00:00Z', 'seed');
INSERT INTO comments (id, issue_id, body, created_at, created_by) VALUES ('seed-c1', 'seed-t1', 'a comment', '2026-01-03T00:00:00Z', 'alice');
INSERT INTO labels (issue_id, label, created_at, created_by) VALUES ('seed-t1', 'seeded', '2026-01-03T00:00:00Z', 'alice');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e1', 'seed-t1', 'update', '', 'alice', '2026-01-03T00:00:00Z', 'stream-1', 'ws-1');
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e1', 'status', 'open', NULL);
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e3a', 'seed-t3', 'start', '', 'alice', '2026-01-05T10:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e3a', 'status', 'open', 'testing');
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e3a', 'assignee', '', 'alice');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e3b', 'seed-t3', 'move', '', 'alice', '2026-01-05T10:00:00.5Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e3b', 'status', 'testing', 'doing');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e4a', 'seed-t4', 'start', '', 'alice', '2026-01-05T11:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e4a', 'status', 'open', 'review');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e4b', 'seed-t4', 'settle', '', 'alice', '2026-01-05T12:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e4b', 'status', 'review', 'doing');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e5a', 'seed-t5', 'start', '', 'alice', '2026-01-04T10:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e5a', 'status', 'backlog', 'doing');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e5b', 'seed-t5', 'move', '', 'alice', '2026-01-04T11:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e5b', 'status', 'doing', 'impl');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e5c', 'seed-t5', 'done', '', 'alice', '2026-01-05T00:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e5c', 'status', 'impl', 'shipped');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e6a', 'seed-t6', 'start', '', 'alice', '2026-01-04T10:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e6a', 'status', 'open', 'doing');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e6b', 'seed-t6', 'move', '', 'alice', '2026-01-04T10:30:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e6b', 'status', 'doing', 'impl');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e7a', 'seed-t7', 'start', '', 'alice', '2026-01-04T10:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e7a', 'status', 'open', 'impl');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e7b', 'seed-t7', 'settle', '', 'alice', '2026-01-04T12:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e7b', 'status', 'impl', 'in_progress');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e8a', 'seed-t8', 'start', '', 'alice', '2026-01-04T10:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e8a', 'status', 'backlog', 'impl');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e8b', 'seed-t8', 'reopen', '', 'alice', '2026-01-04T11:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e8b', 'status', 'impl', 'backlog');
INSERT INTO purges (issue_id, issue_created_at, purged_at, purged_by) VALUES ('seed-gone', '2025-12-01T00:00:00Z', '2026-01-07T00:00:00Z', 'alice');
INSERT INTO plan_reviews (id, issue_id, plan_digest, verdict, laws, created_at, created_by) VALUES ('seed-r1', 'seed-t1', 'dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd', 'pass', 'single-enforcer', '2026-01-03T00:00:00Z', 'carol');
INSERT INTO config_applies (id, content, over_ids, created_at, created_by) VALUES ('seed-cfg1', '[statuses]\nnot_started = ["backlog", "open"]\nactive = ["doing", "testing", "in_progress", "impl"]\nfinished = ["shipped", "closed"]\n', '', '2026-01-02T00:00:00Z', 'alice');
