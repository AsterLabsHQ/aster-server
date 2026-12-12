package metrics

import (
	"maps"
	"strconv"
	"testing"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/testworld/pgfixture"
)

func TestSimpleMetricParticipantSetSelection(t *testing.T) {
	member, err := authz.NewMemberSubject("tenant", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	app, err := authz.NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	restricted := metricRecordSourceJSON{}
	admin := metricRecordSourceJSON{Admin: true, Unrest: true}
	for _, tc := range []struct {
		name   string
		caller Caller
		specs  []metricRecordSourceJSON
		want   bool
	}{
		{"restricted", MemberCaller(member), []metricRecordSourceJSON{restricted}, true},
		{"mixed", MemberCaller(member), []metricRecordSourceJSON{admin, restricted}, true},
		{"admin", MemberCaller(member), []metricRecordSourceJSON{admin}, false},
		{"unrestricted", MemberCaller(member), []metricRecordSourceJSON{{Unrest: true}}, false},
		{"application", InstallationCaller(app, [32]byte{}), []metricRecordSourceJSON{restricted}, false},
		{"public", MemberCaller(member), []metricRecordSourceJSON{{PublicOnly: true}}, false},
	} {
		if got := useMetricParticipantSet(tc.caller, tc.specs); got != tc.want {
			t.Errorf("%s: useMetricParticipantSet = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSimpleMetricParticipantSetOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	// Keep the real SQL authorization functions. Temporary relations allow
	// colliding record IDs in other scopes and a missing current type.
	_, err = tx.ExecContext(ctx, `CREATE TEMP TABLE entity_types (
		tenant_id text, project_id text, id text, visibility text, read_group_ids text[],
		visibility_rules jsonb, PRIMARY KEY (tenant_id, project_id, id));
	INSERT INTO entity_types VALUES
		('tenant','p','private','participants','{}','[]'),
		('tenant','p','open','project','{}','[]'),
		('tenant','p','grouped','participants','{g}','[]'),
		('tenant','p','audience','participants','{}','[{"match":"always","groupIds":["other"]}]'),
		('tenant','admin-project','private','participants','{}','[]');
	CREATE TEMP TABLE records AS SELECT 'tenant'::text tenant_id, project_id, type_id, md5(label)::uuid id,
		label, creator created_by_member_id, '{}'::jsonb attributes,
		CASE WHEN label='deleted' THEN now() END deleted_at, CASE WHEN label='archived' THEN now() END archived_at
		FROM (VALUES
			('p','private','creator','viewer'), ('p','private','assigned',NULL),
			('p','private','role',NULL), ('p','private','multiple',NULL),
			('p','private','wrong-project',NULL), ('p','private','wrong-tenant',NULL),
			('p','private','other-member',NULL), ('p','private','deleted','viewer'),
			('p','private','archived','viewer'), ('p','private','empty-creator',''),
			('p','grouped','in-group','viewer'), ('p','grouped','group-only',NULL),
			('p','grouped','participant-only','outsider'), ('p','audience','denied','viewer'),
			('p','missing','missing-type','viewer'), ('p','open','open',NULL),
			('admin-project','private','admin-only',NULL)
		) AS seed(project_id,type_id,label,creator);
	CREATE TEMP TABLE record_assignees (tenant_id text,project_id text,record_id uuid,member_id text);
	INSERT INTO record_assignees VALUES
		('tenant','p',md5('assigned')::uuid,'viewer'), ('tenant','p',md5('multiple')::uuid,'viewer'),
		('tenant','elsewhere',md5('wrong-project')::uuid,'viewer'),
		('tenant','p',md5('other-member')::uuid,'someone-else');
	CREATE TEMP TABLE record_role_assignments (tenant_id text,project_id text,record_id uuid,member_id text,role_id text);
	INSERT INTO record_role_assignments VALUES
		('tenant','p',md5('role')::uuid,'viewer','author'),
		('tenant','p',md5('multiple')::uuid,'viewer','author'),
		('tenant','p',md5('multiple')::uuid,'viewer','editor'),
		('elsewhere','p',md5('wrong-tenant')::uuid,'viewer','author');
	CREATE TEMP TABLE tenant_permission_groups (tenant_id text,id text,space_id text,active boolean);
	INSERT INTO tenant_permission_groups VALUES ('tenant','g',NULL,true),('tenant','other',NULL,false);
	CREATE TEMP TABLE tenant_permission_group_effective_members (tenant_id text,group_id text,member_id text);
	INSERT INTO tenant_permission_group_effective_members VALUES ('tenant','g','viewer'),('tenant','other','viewer');
	CREATE TEMP TABLE tenant_members (tenant_id text,id text,disabled_at timestamptz);
	INSERT INTO tenant_members VALUES ('tenant','viewer',NULL),('tenant','outsider',NULL)`)
	if err != nil {
		t.Fatal(err)
	}

	record, kind := authzsql.Table("r"), authzsql.Table("k")
	original := authzsql.TypeVisible(record, kind, authzsql.Param(2))
	set := authzsql.TypeVisibleWithParticipantSet(record, kind, authzsql.Param(1), authzsql.Param(2))
	for _, tc := range []struct {
		viewer any
		want   string
	}{
		{"viewer", "assigned,creator,in-group,multiple,open,role"},
		{"outsider", "open"},
		{"", "open"},
		{nil, "open"},
	} {
		var labels string
		var mismatches int
		err = tx.QueryRowContext(ctx, `SELECT string_agg(r.label,',' ORDER BY r.label COLLATE "C") FILTER (WHERE `+set+`),
			count(*) FILTER (WHERE `+set+` IS DISTINCT FROM `+original+`)
			FROM records r JOIN entity_types k ON (k.tenant_id,k.project_id,k.id)=(r.tenant_id,r.project_id,r.type_id)
			WHERE r.tenant_id=$1 AND r.project_id='p' AND `+authzsql.RecordLifecycle(record, authzsql.Active),
			"tenant", tc.viewer).Scan(&labels, &mismatches)
		if err != nil {
			t.Fatal(err)
		}
		if labels != tc.want || mismatches != 0 {
			t.Errorf("viewer %v: got %q, want %q, differences from TypeVisible = %d", tc.viewer, labels, tc.want, mismatches)
		}
	}

	member, err := authz.NewMemberSubject("tenant", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	specs := []metricRecordSourceJSON{{ProjectID: "admin-project", TypeID: "private", Admin: true, Unrest: true}}
	for _, id := range []string{"private", "grouped", "audience", "missing", "open"} {
		specs = append(specs, metricRecordSourceJSON{ProjectID: "p", TypeID: id, Unrest: id == "open"})
	}
	plan := metricPlan{baseMeasures: []PanoramaMetricMeasure{{ID: "total", Operation: "count"}}}
	for _, grouped := range []bool{false, true} {
		want := map[string]int64{"": 7}
		if grouped {
			plan.input.Dimension = &PanoramaMetricDimension{}
			for i := range specs {
				specs[i].D0Mode = "project"
			}
			want = map[string]int64{"p": 6, "admin-project": 1}
		}
		rows, err := querySimpleRecordBucketsRowsTx(ctx, tx, MemberCaller(member), plan, specs)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int64{}
		for rows.Next() {
			bucket, err := plan.scanBucketRow(rows)
			if err != nil {
				t.Fatal(err)
			}
			key := ""
			if bucket.Key != nil {
				key = *bucket.Key
			}
			total := bucket.Values["total"]
			if _, duplicate := got[key]; duplicate || total == nil || *total != strconv.FormatInt(bucket.RowCount, 10) {
				t.Fatalf("unexpected bucket: %+v", bucket)
			}
			got[key] = bucket.RowCount
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(got, want) {
			t.Errorf("grouped=%v: buckets %v, want %v", grouped, got, want)
		}
	}
}
