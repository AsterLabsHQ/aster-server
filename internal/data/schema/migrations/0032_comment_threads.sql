-- aster:phase=expand
-- Existing writers continue to create roots.
ALTER TABLE record_comments
    ADD COLUMN parent_comment_id uuid,
    ADD CONSTRAINT record_comments_parent_check CHECK (parent_comment_id <> id),
    ADD CONSTRAINT record_comments_parent_fkey FOREIGN KEY (tenant_id, project_id, record_id, parent_comment_id)
        REFERENCES record_comments (tenant_id, project_id, record_id, id) ON DELETE CASCADE;

CREATE INDEX record_comments_replies_idx
    ON record_comments (tenant_id, project_id, record_id, parent_comment_id, created_at, id)
    WHERE parent_comment_id IS NOT NULL AND deleted_at IS NULL;

CREATE TABLE record_comment_reactions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    comment_id uuid NOT NULL,
    member_id text NOT NULL,
    reaction_key text NOT NULL CHECK (reaction_key IN (
        'thumbs_up', 'thumbs_down', 'heart', 'laugh', 'celebrate', 'confused', 'eyes', 'rocket'
    )),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, project_id, record_id, comment_id, reaction_key, member_id),
    CONSTRAINT record_comment_reactions_comment_fkey FOREIGN KEY (tenant_id, project_id, record_id, comment_id)
        REFERENCES record_comments (tenant_id, project_id, record_id, id) ON DELETE CASCADE,
    CONSTRAINT record_comment_reactions_member_fkey FOREIGN KEY (tenant_id, project_id, member_id)
        REFERENCES project_members (tenant_id, project_id, member_id) ON DELETE CASCADE
);

CREATE INDEX record_comment_reactions_member_idx ON record_comment_reactions (tenant_id, project_id, member_id);

-- A purge leaves a cleanup obligation until the worker retires the upload.
CREATE TABLE record_comment_files (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    comment_id uuid,
    file_id uuid NOT NULL,
    position smallint NOT NULL CHECK (position BETWEEN 1 AND 10),
    use_kind text NOT NULL DEFAULT 'attachment' CHECK (use_kind = 'attachment'),
    PRIMARY KEY (tenant_id, project_id, file_id),
    UNIQUE (tenant_id, project_id, record_id, comment_id, position),
    CONSTRAINT record_comment_files_comment_fkey FOREIGN KEY (tenant_id, project_id, record_id, comment_id)
        REFERENCES record_comments (tenant_id, project_id, record_id, id) ON DELETE SET NULL (comment_id),
    CONSTRAINT record_comment_files_object_fkey FOREIGN KEY (tenant_id, project_id, file_id, use_kind)
        REFERENCES file_objects (tenant_id, project_id, id, use_kind)
);

CREATE INDEX record_comment_files_orphans_idx ON record_comment_files (tenant_id, project_id, file_id)
    WHERE comment_id IS NULL;

-- A reply and a follow share one receipt per recipient and creation event.
ALTER TABLE member_follower_notifications
    DROP CONSTRAINT member_follower_notifications_kind_check,
    ADD CONSTRAINT member_follower_notifications_kind_check CHECK (
        kind = 'followed_work_item' OR (kind = 'comment_reply' AND event_type = 'work_item.comment_created'
            AND comment_id IS NOT NULL AND source_node_id IS NULL)
    ) NOT VALID;

ALTER TABLE member_follower_notifications VALIDATE CONSTRAINT member_follower_notifications_kind_check;

CREATE UNIQUE INDEX member_follower_notifications_comment_recipient
    ON member_follower_notifications (tenant_id, project_id, record_id, comment_id, recipient_member_id)
    WHERE comment_id IS NOT NULL;
