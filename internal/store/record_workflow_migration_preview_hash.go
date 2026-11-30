package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

type RecordWorkflowMigrationOutcome struct {
	RecordID string               `json:"recordId"`
	Status   string               `json:"status"`
	Issues   []ConfigurationIssue `json:"issues"`
}

const workflowMigrationDigestLength = sha256.Size * 2

// The first digest binds the selection and the ordered item digests to its
// project and actor. Item digests let apply skip a stale item independently.
func parseWorkflowMigrationPreviewHash(previewHash string, items int) (string, error) {
	if len(previewHash) < 2*workflowMigrationDigestLength || len(previewHash) > (maxRecordWorkflowMigrationBatch+1)*workflowMigrationDigestLength ||
		len(previewHash)%workflowMigrationDigestLength != 0 {
		return "", invalid("invalid_workflow_migration_preview", "请提供有效的流程升级预览摘要")
	}
	raw, err := hex.DecodeString(previewHash)
	if err != nil || hex.EncodeToString(raw) != previewHash {
		return "", invalid("invalid_workflow_migration_preview", "请提供有效的流程升级预览摘要")
	}
	if len(previewHash) != (items+1)*workflowMigrationDigestLength {
		return "", conflict("stale_workflow_migration_preview", "升级选择已变化，请重新预览")
	}
	return previewHash[workflowMigrationDigestLength:], nil
}

func workflowMigrationHash(value any) (string, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:]), nil
}

func workflowMigrationItemHashes(entries []recordWorkflowMigrationEntry) (string, error) {
	var result strings.Builder
	result.Grow(len(entries) * workflowMigrationDigestLength)
	for _, entry := range entries {
		digest, err := workflowMigrationHash(entry.item)
		if err != nil {
			return "", err
		}
		result.WriteString(digest)
	}
	return result.String(), nil
}

func (scope recordWorkflowMigrationScope) workflowMigrationPreviewHash(input RecordWorkflowMigrationInput, itemHashes string) (string, error) {
	digest, err := workflowMigrationHash(struct {
		Tenant, Member, Project string
		Input                   RecordWorkflowMigrationInput
		Items                   string
	}{scope.access.actor.TenantID, scope.access.actor.MemberID, scope.access.projectID, input, itemHashes})
	if err != nil {
		return "", err
	}
	return digest + itemHashes, nil
}

func (scope recordWorkflowMigrationScope) verifyWorkflowMigrationPreviewHash(input RecordWorkflowMigrationInput, previewHash, itemHashes string) error {
	expected, err := scope.workflowMigrationPreviewHash(input, itemHashes)
	if err != nil {
		return err
	}
	if expected != previewHash {
		return conflict("stale_workflow_migration_preview", "升级选择已变化，请重新预览")
	}
	return nil
}

func (scope recordWorkflowMigrationScope) skipChangedWorkflowMigrationEntries(ctx context.Context, input RecordWorkflowMigrationInput,
	entries []recordWorkflowMigrationEntry, expected string) error {
	current, err := workflowMigrationItemHashes(entries)
	if err != nil {
		return err
	}
	for i := range entries {
		entry := &entries[i]
		offset := i * workflowMigrationDigestLength
		if current[offset:offset+workflowMigrationDigestLength] == expected[offset:offset+workflowMigrationDigestLength] {
			continue
		}
		if len(entry.item.Issues) == 0 {
			entry.issue("stale_workflow_migration_preview", "此工作项的升级方案已变化，请重新预览")
		}
		entry.item.Action = "blocked"
	}
	// Removing a stale planned completion can make other selected work items
	// ineligible. Recheck the remaining set before doing any writes.
	if err := scope.checkBatchPredecessors(ctx, input, entries); err != nil {
		return err
	}
	for i := range entries {
		if len(entries[i].item.Issues) > 0 {
			entries[i].item.Action = "blocked"
		}
	}
	return nil
}
