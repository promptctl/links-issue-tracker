-- Seed: a store valid at v12 (00012_config_applies.sql), filling every table its Up or Down reads or rewrites.
REPLACE INTO meta (meta_key, meta_value) VALUES ('seed_marker', 'v12');
INSERT INTO issues (id, title, description, agent_prompt, status, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-epic', 'Seed epic', 'the container', NULL, NULL, 0, 'epic', 'core', '', '2026-01-01T00:00:00Z', '2026-01-02T00:00:00Z', NULL, NULL, NULL, 'a0', 'lane-X', NULL, NULL, NULL, '');
INSERT INTO issues (id, title, description, agent_prompt, status, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t1', 'Seed open task', 'open work', 'do the thing', 'open', 1, 'task', 'core', 'alice', '2026-01-01T00:00:00Z', '2026-01-03T00:00:00Z', NULL, NULL, NULL, 'a1', 'lane-X', NULL, NULL, NULL, 'plan: seeded');
INSERT INTO issues (id, title, description, agent_prompt, status, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t2', 'Seed duplicate', 'closed as a duplicate', NULL, 'closed', 0, 'bug', 'core', 'bob', '2026-01-01T00:00:00Z', '2026-01-04T00:00:00Z', '2026-01-04T00:00:00Z', NULL, NULL, 'a2', 'lane-X', 'duplicate', 'seed-t1', NULL, '');
INSERT INTO issues (id, title, description, agent_prompt, status, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t3', 'Seed follow-up', 'filed after seed-t2', NULL, 'in_progress', 0, 'chore', 'core', '', '2026-01-05T00:00:00Z', '2026-01-05T00:00:00Z', NULL, '2026-01-06T00:00:00Z', NULL, 'a3', 'lane-X', NULL, NULL, 'seed-t2', '');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t1', 'seed-epic', 'parent-child', '2026-01-01T00:00:00Z', 'seed');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t2', 'seed-epic', 'parent-child', '2026-01-01T00:00:00Z', 'seed');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t3', 'seed-epic', 'parent-child', '2026-01-01T00:00:00Z', 'seed');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t3', 'seed-t1', 'blocked-by', '2026-01-05T00:00:00Z', 'seed');
INSERT INTO comments (id, issue_id, body, created_at, created_by) VALUES ('seed-c1', 'seed-t1', 'a comment', '2026-01-03T00:00:00Z', 'alice');
INSERT INTO labels (issue_id, label, created_at, created_by) VALUES ('seed-t1', 'seeded', '2026-01-03T00:00:00Z', 'alice');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e1', 'seed-t1', 'update', 'seeded', 'alice', '2026-01-03T00:00:00Z', 'stream-1', 'ws-1');
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e1', 'status', 'open', NULL);
INSERT INTO purges (issue_id, issue_created_at, purged_at, purged_by) VALUES ('seed-gone', '2025-12-01T00:00:00Z', '2026-01-07T00:00:00Z', 'alice');
INSERT INTO plan_reviews (id, issue_id, plan_digest, verdict, laws, created_at, created_by) VALUES ('seed-r1', 'seed-t1', 'dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd', 'pass', 'single-enforcer', '2026-01-03T00:00:00Z', 'carol');
INSERT INTO config_applies (id, content, over_ids, created_at, created_by) VALUES ('seed-cfg1', '[snapshot]\nretention_budget = 3\n', '', '2026-01-08T00:00:00Z', 'alice');
INSERT INTO config_applies (id, content, over_ids, created_at, created_by) VALUES ('seed-cfg2', '[sync]\ncadence = "on-push"\n', 'seed-cfg1', '2026-01-09T00:00:00Z', 'bob');
-- Tickets in progress, each with the phase history v13's Up places it from.
-- seed-t4: a phase half a second after its start, in the same second; text
-- sorts '...05.5Z' before '...05Z', so it is in impl only by instant.
INSERT INTO issues (id, title, description, agent_prompt, status, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t4', 'Seed impl', '', NULL, 'in_progress', 0, 'task', 'core', '', '2026-01-06T00:00:00Z', '2026-01-06T00:00:00Z', NULL, NULL, NULL, 'a4', 'lane-X', NULL, NULL, NULL, '');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t4', 'seed-epic', 'parent-child', '2026-01-06T00:00:00Z', 'seed');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e4a', 'seed-t4', 'start', '', 'alice', '2026-01-06T10:00:05Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e4a', 'status', 'open', 'in_progress');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e4b', 'seed-t4', 'phase', '', 'alice', '2026-01-06T10:00:05.5Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e4b', 'phase', 'plan', 'impl');
-- seed-t5: closed out of impl, entered at .15s after review at .1s; text sorts
-- '.1Z' after '.15Z'.
INSERT INTO issues (id, title, description, agent_prompt, status, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t5', 'Seed closed from impl', '', NULL, 'closed', 0, 'task', 'core', '', '2026-01-06T00:00:00Z', '2026-01-06T00:00:00Z', '2026-01-06T10:00:02Z', NULL, NULL, 'a5', 'lane-X', NULL, NULL, NULL, '');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t5', 'seed-epic', 'parent-child', '2026-01-06T00:00:00Z', 'seed');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e5a', 'seed-t5', 'start', '', 'alice', '2026-01-06T10:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e5a', 'status', 'open', 'in_progress');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e5b', 'seed-t5', 'phase', '', 'alice', '2026-01-06T10:00:01.15Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e5b', 'phase', 'review', 'impl');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e5c', 'seed-t5', 'phase', '', 'alice', '2026-01-06T10:00:01.1Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e5c', 'phase', 'plan', 'review');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e5d', 'seed-t5', 'close', '', 'alice', '2026-01-06T10:00:02Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e5d', 'status', 'in_progress', 'closed');
-- seed-t6: reopened out of review and started again, so back in plan.
INSERT INTO issues (id, title, description, agent_prompt, status, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t6', 'Seed restarted', '', NULL, 'in_progress', 0, 'task', 'core', '', '2026-01-06T00:00:00Z', '2026-01-06T00:00:00Z', NULL, NULL, NULL, 'a6', 'lane-X', NULL, NULL, NULL, '');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t6', 'seed-epic', 'parent-child', '2026-01-06T00:00:00Z', 'seed');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e6a', 'seed-t6', 'start', '', 'alice', '2026-01-06T11:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e6a', 'status', 'open', 'in_progress');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e6b', 'seed-t6', 'phase', '', 'alice', '2026-01-06T11:00:01Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e6b', 'phase', 'plan', 'review');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e6c', 'seed-t6', 'reopen', '', 'alice', '2026-01-06T11:00:02Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e6c', 'status', 'in_progress', 'open');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e6d', 'seed-t6', 'start', '', 'alice', '2026-01-06T11:00:03Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e6d', 'status', 'open', 'in_progress');
-- seed-t7: a phase stamped with an offset, an hour before the later phase in
-- UTC though later as text; and a deleted ticket.
INSERT INTO issues (id, title, description, agent_prompt, status, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t7', 'Seed offset', '', NULL, 'in_progress', 0, 'task', 'core', '', '2026-01-06T00:00:00Z', '2026-01-06T00:00:00Z', NULL, NULL, '2026-01-08T00:00:00Z', 'a7', 'lane-X', NULL, NULL, NULL, '');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t7', 'seed-epic', 'parent-child', '2026-01-06T00:00:00Z', 'seed');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e7a', 'seed-t7', 'phase', '', 'alice', '2026-01-07T12:00:00+02:00', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e7a', 'phase', 'plan', 'merge');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e7b', 'seed-t7', 'phase', '', 'alice', '2026-01-07T11:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e7b', 'phase', 'merge', 'impl');
-- seed-t8: two phases at one instant, the higher id the newer.
INSERT INTO issues (id, title, description, agent_prompt, status, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at, item_rank, lane, resolution, redirect_target, follows_up, work_plan) VALUES ('seed-t8', 'Seed tie', '', NULL, 'in_progress', 0, 'task', 'core', '', '2026-01-06T00:00:00Z', '2026-01-06T00:00:00Z', NULL, NULL, NULL, 'a8', 'lane-X', NULL, NULL, NULL, '');
INSERT INTO relations (src_id, dst_id, type, created_at, created_by) VALUES ('seed-t8', 'seed-epic', 'parent-child', '2026-01-06T00:00:00Z', 'seed');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e8a', 'seed-t8', 'phase', '', 'alice', '2026-01-07T09:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e8a', 'phase', 'plan', 'merge');
INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES ('seed-e8b', 'seed-t8', 'phase', '', 'alice', '2026-01-07T09:00:00Z', NULL, NULL);
INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES ('seed-e8b', 'phase', 'merge', 'review');
