CREATE TABLE panorama_workload_view_pins (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    view_id text NOT NULL,
    pinned_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, member_id, view_id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, view_id) REFERENCES panorama_views (tenant_id, id) ON DELETE CASCADE
);

CREATE INDEX panorama_workload_view_pins_by_view ON panorama_workload_view_pins (tenant_id, view_id);
