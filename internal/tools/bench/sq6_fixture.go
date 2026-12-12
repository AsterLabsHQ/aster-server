package bench

import (
	"context"
	"database/sql"
	"fmt"
)

// SQ6RecordVolume counts persisted work items in a scenario's project scope.
type SQ6RecordVolume struct {
	Projects int `json:"projects"`
	Total    int `json:"total"`
	Active   int `json:"active"`
	Archived int `json:"archived"`
	Deleted  int `json:"deleted"`
}

// SQ6FixtureVolumes reports the actual single-project and multi-project footprints.
type SQ6FixtureVolumes struct {
	SingleProject SQ6RecordVolume `json:"singleProject"`
	MultiProject  SQ6RecordVolume `json:"multiProject"`
}

// LoadSQ6FixtureVolumes verifies the database has exactly the expected fixture
// volume in every scenario project. Call it before workers start writing.
func LoadSQ6FixtureVolumes(ctx context.Context, db *sql.DB, manifest Manifest) (SQ6FixtureVolumes, error) {
	return loadSQ6FixtureVolumes(ctx, db, manifest, SQ6SignoffScale)
}

func loadSQ6FixtureVolumes(ctx context.Context, db *sql.DB, manifest Manifest, scale Scale) (SQ6FixtureVolumes, error) {
	if manifest.ScaleName != scale.Name || manifest.TenantID == "" || scale.Projects == 0 || len(manifest.ProjectIDs) != scale.Projects ||
		manifest.LargestProjectID == "" || manifest.LargestProjectID != manifest.ProjectIDs[0] {
		return SQ6FixtureVolumes{}, fmt.Errorf("verify %s fixture: expected tenant and %d projects with the largest project first, got scale %q and %d projects",
			scale.Name, scale.Projects, manifest.ScaleName, len(manifest.ProjectIDs))
	}

	rows, err := db.QueryContext(ctx, `
		SELECT project_id, count(*),
			count(*) FILTER (WHERE archived_at IS NULL AND deleted_at IS NULL),
			count(*) FILTER (WHERE archived_at IS NOT NULL AND deleted_at IS NULL),
			count(*) FILTER (WHERE deleted_at IS NOT NULL)
		FROM records
		WHERE tenant_id = $1
		GROUP BY project_id
		ORDER BY project_id COLLATE "C"`, manifest.TenantID)
	if err != nil {
		return SQ6FixtureVolumes{}, fmt.Errorf("count %s fixture records: %w", scale.Name, err)
	}
	defer rows.Close()

	expected := scale.ProjectRecordCounts()
	var volumes SQ6FixtureVolumes
	for rows.Next() {
		var projectID string
		project := SQ6RecordVolume{Projects: 1}
		if err := rows.Scan(&projectID, &project.Total, &project.Active, &project.Archived, &project.Deleted); err != nil {
			return SQ6FixtureVolumes{}, fmt.Errorf("read %s fixture project counts: %w", scale.Name, err)
		}
		index := volumes.MultiProject.Projects
		if index >= len(expected) || projectID != manifest.ProjectIDs[index] {
			return SQ6FixtureVolumes{}, fmt.Errorf("verify %s fixture: unexpected project %q at position %d", scale.Name, projectID, index)
		}
		if project.Total != expected[index] {
			return SQ6FixtureVolumes{}, fmt.Errorf("verify %s fixture: project %q has %d records, want %d", scale.Name, projectID, project.Total, expected[index])
		}
		if index == 0 {
			volumes.SingleProject = project
		}
		volumes.MultiProject.Projects++
		volumes.MultiProject.Total += project.Total
		volumes.MultiProject.Active += project.Active
		volumes.MultiProject.Archived += project.Archived
		volumes.MultiProject.Deleted += project.Deleted
	}
	if err := rows.Err(); err != nil {
		return SQ6FixtureVolumes{}, fmt.Errorf("read %s fixture project counts: %w", scale.Name, err)
	}
	if volumes.MultiProject.Projects != scale.Projects {
		return SQ6FixtureVolumes{}, fmt.Errorf("verify %s fixture: found records in %d projects, want %d",
			scale.Name, volumes.MultiProject.Projects, scale.Projects)
	}
	return volumes, nil
}
