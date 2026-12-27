INSERT INTO tenants (id, name, slug) VALUES ('demo', 'Ones 制作团队', 'demo');
INSERT INTO users (id, name, managed_by_tenant_id) VALUES
    ('019b76da-a801-7a87-858d-5ed207400001', '制片', 'demo'),
    ('019b76da-a801-7a87-858d-5ed207400002', '小周', 'demo'),
    ('019b76da-a801-7a87-858d-5ed207400003', '小陈', 'demo'),
    ('019b76da-a801-7a87-858d-5ed207400004', '小林', 'demo'),
    ('019b76da-a801-7a87-858d-5ed207400005', '小方', 'demo');
INSERT INTO tenant_members (tenant_id, id, user_id) VALUES
    ('demo', 'producer', '019b76da-a801-7a87-858d-5ed207400001'),
    ('demo', 'zhou', '019b76da-a801-7a87-858d-5ed207400002'),
    ('demo', 'chen', '019b76da-a801-7a87-858d-5ed207400003'),
    ('demo', 'lin', '019b76da-a801-7a87-858d-5ed207400004'),
    ('demo', 'fang', '019b76da-a801-7a87-858d-5ed207400005');
INSERT INTO managed_logins (tenant_id, login, user_id)
    SELECT tenant_id, id, user_id FROM tenant_members WHERE tenant_id = 'demo';
INSERT INTO account_passwords (user_id)
    SELECT user_id FROM tenant_members WHERE tenant_id = 'demo';
INSERT INTO spaces (tenant_id, id, name) VALUES ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', '动画试点项目');
INSERT INTO space_access_policies (tenant_id, space_id, revision) VALUES ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 1);
INSERT INTO projects (tenant_id, id, name, space_id) VALUES ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', '动画试点项目', '019b76da-a800-7afb-8cc7-19e3a0ae7724');
INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition)
VALUES ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 1, '{"types":["shot","asset","task"],"relations":["cast","props","shot_reference"]}',
    '{"revision":1,"types":[{"id":"shot","key":"shot","name":"镜头","fieldBindings":[{"fieldId":"shot_code"},{"fieldId":"shot_frames"}],"roleIds":[],"workflowIds":[]},{"id":"asset","key":"asset","name":"资产","fieldBindings":[{"fieldId":"asset_class"}],"roleIds":[],"workflowIds":[]},{"id":"task","key":"task","name":"任务","isTask":true,"fieldBindings":[{"fieldId":"task_step"}],"roleIds":[],"workflowIds":[]}],"fields":[{"id":"shot_code","key":"code","name":"镜头编号","kind":"text"},{"id":"shot_frames","key":"frames","name":"帧数","kind":"number"},{"id":"asset_class","key":"category","name":"资产类别","kind":"select","options":[{"id":"character","label":"角色"},{"id":"prop","label":"道具"}]},{"id":"task_step","key":"step","name":"工序","kind":"select","options":[{"id":"modeling","label":"建模"},{"id":"rigging","label":"绑定"},{"id":"compositing","label":"合成"}]}],"roles":[],"relations":[{"id":"cast","name":"出场角色","reverseName":"出现镜头","sourceTypeId":"shot","targetTypeId":"asset","targetFieldId":"asset_class","targetOptionId":"character"},{"id":"props","name":"使用道具","reverseName":"使用镜头","sourceTypeId":"shot","targetTypeId":"asset","targetFieldId":"asset_class","targetOptionId":"prop"},{"id":"shot_reference","name":"参考镜头","reverseName":"被参考镜头","sourceTypeId":"shot","targetTypeId":"shot","sourceMax":1}],"workflows":[],"forms":[]}');
UPDATE projects SET current_config_revision = 1 WHERE tenant_id = 'demo' AND id = '019b76da-a800-7afb-8cc7-19e3a0ae7724';
INSERT INTO project_members (tenant_id, project_id, member_id, role) VALUES
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'producer', 'admin'), ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'zhou', 'editor'),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'chen', 'editor'), ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'lin', 'editor'),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'fang', 'editor');
INSERT INTO space_members (tenant_id, space_id, member_id, role)
SELECT tenant_id, project_id, member_id, CASE WHEN role = 'admin' THEN 'admin' ELSE 'member' END
FROM project_members WHERE tenant_id = 'demo' AND project_id = '019b76da-a800-7afb-8cc7-19e3a0ae7724';
INSERT INTO entity_types (tenant_id, project_id, id, key, name, is_task, position) VALUES
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'shot', 'shot', '镜头', false, 1),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'asset', 'asset', '资产', false, 2),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'task', 'task', '任务', true, 3);
INSERT INTO module_defs (tenant_id, project_id, id, type_id, name, position) VALUES
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'shots', 'shot', '镜头', 1),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'assets', 'asset', '资产', 2),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'tasks', 'task', '任务', 3);
INSERT INTO field_defs (tenant_id, project_id, type_id, id, key, name, kind, position) VALUES
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'shot', 'shot_code', 'code', '镜头编号', 'text', 1),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'shot', 'shot_frames', 'frames', '帧数', 'number', 2),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'asset', 'asset_class', 'category', '资产类别', 'select', 1),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'task', 'task_step', 'step', '工序', 'select', 1);
INSERT INTO field_options (tenant_id, project_id, type_id, field_id, id, label, position) VALUES
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'asset', 'asset_class', 'character', '角色', 1),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'asset', 'asset_class', 'prop', '道具', 2),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'task', 'task_step', 'modeling', '建模', 1),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'task', 'task_step', 'rigging', '绑定', 2),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'task', 'task_step', 'compositing', '合成', 3);
INSERT INTO relation_defs (tenant_id, project_id, id, name, reverse_name,
    source_type_id, target_type_id, target_field_id, target_option_id, source_max) VALUES
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'cast', '出场角色', '出现镜头', 'shot', 'asset', 'asset_class', 'character', NULL),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'props', '使用道具', '使用镜头', 'shot', 'asset', 'asset_class', 'prop', NULL),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'shot_reference', '参考镜头', '被参考镜头', 'shot', 'shot', NULL, NULL, 1);
INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot)
SELECT tenant_id, project_id, 1, id, '', '{
    "initialStatusId": "todo",
    "statuses": [
        {"id": "todo", "name": "待开始", "category": "todo"},
        {"id": "in_progress", "name": "进行中", "category": "in_progress"},
        {"id": "done", "name": "已完成", "category": "done"}
    ],
    "transitions": [
        {"from": "todo", "to": "in_progress"},
        {"from": "in_progress", "to": "todo"},
        {"from": "in_progress", "to": "done"},
        {"from": "done", "to": "in_progress"}
    ]
}'::jsonb
FROM entity_types WHERE (tenant_id, project_id) = ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724');
INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, config_revision, flow_key, status_entered_at, status_entered_revision) VALUES
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', '019b76da-a800-7e34-a779-9aa59db4f3b1', 'shot', '山路相遇', 'in_progress', '{"shot_code":"SH010","shot_frames":144}', 1, '', now(), 1),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', '019b76da-a800-7943-939f-c3f841111e4d', 'shot', '灯下告别', 'todo', '{"shot_code":"SH020","shot_frames":96}', 1, '', now(), 1),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', '019b76da-a800-7a7e-a72e-1a1db27d0a42', 'asset', '阿岚', 'in_progress', '{"asset_class":"character"}', 1, '', now(), 1),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', '019b76da-a800-7e9f-b49c-114185129b7d', 'asset', '阿禾', 'todo', '{"asset_class":"character"}', 1, '', now(), 1),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', '019b76da-a800-7355-a2cb-45c84153a2a1', 'asset', '油灯', 'done', '{"asset_class":"prop"}', 1, '', now(), 1),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', '019b76da-a800-7ace-b016-428607d88f5c', 'task', '阿岚建模', 'in_progress', '{"task_step":"modeling"}', 1, '', now(), 1),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', '019b76da-a800-753e-924a-1d5d2e72d1c7', 'task', '阿岚绑定', 'todo', '{"task_step":"rigging"}', 1, '', now(), 1);
INSERT INTO tasks (tenant_id, project_id, id, owner_id) VALUES
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', '019b76da-a800-7ace-b016-428607d88f5c', '019b76da-a800-7a7e-a72e-1a1db27d0a42'),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', '019b76da-a800-753e-924a-1d5d2e72d1c7', '019b76da-a800-7a7e-a72e-1a1db27d0a42');
INSERT INTO record_assignees (tenant_id, project_id, record_id, member_id) VALUES
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', '019b76da-a800-7ace-b016-428607d88f5c', 'zhou'), ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', '019b76da-a800-7ace-b016-428607d88f5c', 'chen'),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', '019b76da-a800-753e-924a-1d5d2e72d1c7', 'lin');
INSERT INTO record_links (tenant_id, project_id, relation_id, source_type_id, target_type_id, source_id, target_id) VALUES
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'cast', 'shot', 'asset', '019b76da-a800-7e34-a779-9aa59db4f3b1', '019b76da-a800-7a7e-a72e-1a1db27d0a42'),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'cast', 'shot', 'asset', '019b76da-a800-7e34-a779-9aa59db4f3b1', '019b76da-a800-7e9f-b49c-114185129b7d'),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'cast', 'shot', 'asset', '019b76da-a800-7943-939f-c3f841111e4d', '019b76da-a800-7a7e-a72e-1a1db27d0a42'),
    ('demo', '019b76da-a800-7afb-8cc7-19e3a0ae7724', 'props', 'shot', 'asset', '019b76da-a800-7e34-a779-9aa59db4f3b1', '019b76da-a800-7355-a2cb-45c84153a2a1');
