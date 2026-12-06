package api

import (
	"context"

	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/store"
)

// WithSpaceCommands supplies the old HTTP signatures while Definition owns all
// space mutations. The dedicated HTTP adapter replaces this wiring in the
// next commit.
func WithSpaceCommands(service *definition.Service) store.StoreOption {
	return store.WithSpaceCommands(store.SpaceCommands{
		CreateSpace: func(ctx context.Context, actor store.Principal, name string) (store.Space, error) {
			result, err := service.CreateSpace(ctx, DefinitionActor(actor), name)
			return store.Space(result), err
		},
		SetSpaceMember: func(ctx context.Context, actor store.Principal, spaceID, memberID, role string) (store.SpaceMember, error) {
			result, err := service.SetSpaceMember(ctx, DefinitionActor(actor), spaceID, memberID, role)
			return store.SpaceMember(result), err
		},
		RemoveSpaceMember: func(ctx context.Context, actor store.Principal, spaceID, memberID string) error {
			return service.RemoveSpaceMember(ctx, DefinitionActor(actor), spaceID, memberID)
		},
		UpdateSpaceSettings: func(ctx context.Context, actor store.Principal, spaceID string, input store.UpdateSpaceSettingsInput) (store.SpaceSettings, error) {
			result, err := service.UpdateSpaceSettings(ctx, DefinitionActor(actor), spaceID, definition.UpdateSpaceSettingsInput(input))
			return store.SpaceSettings(result), err
		},
		DeleteSpace: func(ctx context.Context, actor store.Principal, spaceID string, input store.DeleteSpaceInput) (store.SpaceRecycleBinEntry, error) {
			result, err := service.DeleteSpace(ctx, DefinitionActor(actor), spaceID, definition.DeleteSpaceInput(input))
			return store.SpaceRecycleBinEntry(result), err
		},
		RestoreSpaceFromRecycleBin: func(ctx context.Context, actor store.Principal, spaceID string, revision int64) (store.SpaceRecycleBinEntry, error) {
			result, err := service.RestoreSpaceFromRecycleBin(ctx, DefinitionActor(actor), spaceID, revision)
			return store.SpaceRecycleBinEntry(result), err
		},
		ReplaceSpaceAccessPolicy: func(ctx context.Context, actor store.Principal, spaceID string, input store.ReplaceSpaceAccessPolicyInput) (store.SpaceAccessPolicy, error) {
			result, err := service.ReplaceSpaceAccessPolicy(ctx, DefinitionActor(actor), spaceID, definition.ReplaceSpaceAccessPolicyInput(input))
			return store.SpaceAccessPolicy(result), err
		},
		SubmitSpaceAccessRequest: func(ctx context.Context, actor store.Principal, spaceID, idempotencyKey string, input store.SubmitSpaceAccessRequestInput) (store.SpaceAccessRequest, error) {
			result, err := service.SubmitSpaceAccessRequest(ctx, DefinitionActor(actor), spaceID, idempotencyKey, definition.SubmitSpaceAccessRequestInput(input))
			return store.SpaceAccessRequest(result), err
		},
		DecideSpaceAccessRequest: func(ctx context.Context, actor store.Principal, spaceID, requestID string, input store.DecideSpaceAccessRequestInput) (store.SpaceAccessRequest, error) {
			result, err := service.DecideSpaceAccessRequest(ctx, DefinitionActor(actor), spaceID, requestID, definition.DecideSpaceAccessRequestInput(input))
			return store.SpaceAccessRequest(result), err
		},
		ReplaceSpaceDepartmentGrants: func(ctx context.Context, actor store.Principal, spaceID string, input store.SpaceDepartmentGrantsInput) (store.SpaceDepartmentGrants, error) {
			result, err := service.ReplaceSpaceDepartmentGrants(ctx, DefinitionActor(actor), spaceID, definition.SpaceDepartmentGrantsInput(input))
			return store.SpaceDepartmentGrants(result), err
		},
		CreateSpaceUserGroup: func(ctx context.Context, actor store.Principal, spaceID string, input store.CreateTenantPermissionGroupInput) (store.TenantPermissionGroup, error) {
			return service.CreateSpaceUserGroup(ctx, DefinitionActor(actor), spaceID, input)
		},
		UpdateSpaceUserGroup: func(ctx context.Context, actor store.Principal, spaceID, groupID string, input store.UpdateTenantPermissionGroupInput) (store.TenantPermissionGroup, error) {
			return service.UpdateSpaceUserGroup(ctx, DefinitionActor(actor), spaceID, groupID, input)
		},
		ReplaceSpaceBusinessLineNodeGrants: func(ctx context.Context, actor store.Principal, spaceID, lineID string, input store.ReplaceBusinessLineNodeGrantsInput) (store.BusinessLineNodeGrants, error) {
			command := definition.ReplaceBusinessLineNodeGrantsInput{Revision: input.Revision}
			if input.Grants != nil {
				command.Grants = make([]definition.BusinessLineNodeGrant, len(input.Grants))
				for i, grant := range input.Grants {
					command.Grants[i] = definition.BusinessLineNodeGrant(grant)
				}
			}
			result, err := service.ReplaceSpaceBusinessLineNodeGrants(ctx, DefinitionActor(actor), spaceID, lineID, command)
			if err != nil {
				return store.BusinessLineNodeGrants{}, err
			}
			grants := make([]store.BusinessLineNodeGrant, len(result.Grants))
			for i, grant := range result.Grants {
				grants[i] = store.BusinessLineNodeGrant(grant)
			}
			return store.BusinessLineNodeGrants{Revision: result.Revision, Grants: grants}, nil
		},
		ReplaceSpaceBusinessLines: func(ctx context.Context, actor store.Principal, spaceID string, input store.ReplaceBusinessLineDirectoryInput) (store.BusinessLineDirectory, error) {
			result, err := service.ReplaceSpaceBusinessLines(ctx, DefinitionActor(actor), spaceID, definition.ReplaceBusinessLineDirectoryInput(input))
			return store.BusinessLineDirectory(result), err
		},
	})
}
