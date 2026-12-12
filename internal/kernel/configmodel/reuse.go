package configmodel

import (
	"time"
)

type CreateWorkItemTypeReuseInput struct {
	SourceProjectID  string            `json:"sourceProjectId,omitempty"`
	SourceTemplateID string            `json:"sourceTemplateId,omitempty"`
	SourceTypeID     string            `json:"sourceTypeId"`
	GroupMappings    map[string]string `json:"groupMappings,omitempty"`
}

type WorkItemTypeReuse struct {
	ID                    string     `json:"id"`
	TargetProjectID       string     `json:"targetProjectId"`
	TargetTypeID          string     `json:"targetTypeId,omitempty"`
	SourceSpaceID         string     `json:"sourceSpaceId"`
	SourceProjectID       string     `json:"sourceProjectId,omitempty"`
	SourceTemplateID      string     `json:"sourceTemplateId,omitempty"`
	SourceTypeID          string     `json:"sourceTypeId"`
	SourceRevision        int64      `json:"sourceRevision"`
	TargetProjectRevision int64      `json:"targetProjectRevision"`
	State                 string     `json:"state"`
	SyncStopped           bool       `json:"syncStopped"`
	IssueCode             string     `json:"issueCode,omitempty"`
	CreatedAt             time.Time  `json:"createdAt"`
	UpdatedAt             time.Time  `json:"updatedAt"`
	DetachedAt            *time.Time `json:"detachedAt,omitempty"`
}
