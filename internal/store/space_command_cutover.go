package store

import (
	"context"
	"errors"
)

// SpaceCommands connects the existing HTTP contract to Definition until the
// HTTP adapter is mounted in the next commit.
type SpaceCommands struct {
	CreateSpace                        func(ctx context.Context, actor Principal, name string) (Space, error)
	SetSpaceMember                     func(ctx context.Context, actor Principal, spaceID, memberID, role string) (SpaceMember, error)
	RemoveSpaceMember                  func(ctx context.Context, actor Principal, spaceID, memberID string) error
	UpdateSpaceSettings                func(ctx context.Context, actor Principal, spaceID string, input UpdateSpaceSettingsInput) (SpaceSettings, error)
	DeleteSpace                        func(ctx context.Context, actor Principal, spaceID string, input DeleteSpaceInput) (SpaceRecycleBinEntry, error)
	RestoreSpaceFromRecycleBin         func(ctx context.Context, actor Principal, spaceID string, revision int64) (SpaceRecycleBinEntry, error)
	ReplaceSpaceAccessPolicy           func(ctx context.Context, actor Principal, spaceID string, input ReplaceSpaceAccessPolicyInput) (SpaceAccessPolicy, error)
	SubmitSpaceAccessRequest           func(ctx context.Context, actor Principal, spaceID, idempotencyKey string, input SubmitSpaceAccessRequestInput) (SpaceAccessRequest, error)
	DecideSpaceAccessRequest           func(ctx context.Context, actor Principal, spaceID, requestID string, input DecideSpaceAccessRequestInput) (SpaceAccessRequest, error)
	ReplaceSpaceDepartmentGrants       func(ctx context.Context, actor Principal, spaceID string, input SpaceDepartmentGrantsInput) (SpaceDepartmentGrants, error)
	CreateSpaceUserGroup               func(ctx context.Context, actor Principal, spaceID string, input CreateTenantPermissionGroupInput) (TenantPermissionGroup, error)
	UpdateSpaceUserGroup               func(ctx context.Context, actor Principal, spaceID, groupID string, input UpdateTenantPermissionGroupInput) (TenantPermissionGroup, error)
	ReplaceSpaceBusinessLineNodeGrants func(ctx context.Context, actor Principal, spaceID, lineID string, input ReplaceBusinessLineNodeGrantsInput) (BusinessLineNodeGrants, error)
	ReplaceSpaceBusinessLines          func(ctx context.Context, actor Principal, spaceID string, input ReplaceBusinessLineDirectoryInput) (BusinessLineDirectory, error)
}

func WithSpaceCommands(commands SpaceCommands) StoreOption {
	return func(s *Store) { s.spaceCommands = &commands }
}

func (s *Store) requireSpaceCommand() error {
	if s.spaceCommands == nil {
		return errors.New("space commands are not configured")
	}
	return nil
}

func (s *Store) CreateSpace(ctx context.Context, actor Principal, name string) (Space, error) {
	if err := s.requireSpaceCommand(); err != nil {
		return Space{}, err
	}
	return s.spaceCommands.CreateSpace(ctx, actor, name)
}

func (s *Store) SetSpaceMember(ctx context.Context, actor Principal, spaceID, memberID, role string) (SpaceMember, error) {
	if err := s.requireSpaceCommand(); err != nil {
		return SpaceMember{}, err
	}
	return s.spaceCommands.SetSpaceMember(ctx, actor, spaceID, memberID, role)
}

func (s *Store) RemoveSpaceMember(ctx context.Context, actor Principal, spaceID, memberID string) error {
	if err := s.requireSpaceCommand(); err != nil {
		return err
	}
	return s.spaceCommands.RemoveSpaceMember(ctx, actor, spaceID, memberID)
}

func (s *Store) UpdateSpaceSettings(ctx context.Context, actor Principal, spaceID string, input UpdateSpaceSettingsInput) (SpaceSettings, error) {
	if err := s.requireSpaceCommand(); err != nil {
		return SpaceSettings{}, err
	}
	return s.spaceCommands.UpdateSpaceSettings(ctx, actor, spaceID, input)
}

func (s *Store) DeleteSpace(ctx context.Context, actor Principal, spaceID string, input DeleteSpaceInput) (SpaceRecycleBinEntry, error) {
	if err := s.requireSpaceCommand(); err != nil {
		return SpaceRecycleBinEntry{}, err
	}
	return s.spaceCommands.DeleteSpace(ctx, actor, spaceID, input)
}

func (s *Store) RestoreSpaceFromRecycleBin(ctx context.Context, actor Principal, spaceID string, revision int64) (SpaceRecycleBinEntry, error) {
	if err := s.requireSpaceCommand(); err != nil {
		return SpaceRecycleBinEntry{}, err
	}
	return s.spaceCommands.RestoreSpaceFromRecycleBin(ctx, actor, spaceID, revision)
}

func (s *Store) ReplaceSpaceAccessPolicy(ctx context.Context, actor Principal, spaceID string, input ReplaceSpaceAccessPolicyInput) (SpaceAccessPolicy, error) {
	if err := s.requireSpaceCommand(); err != nil {
		return SpaceAccessPolicy{}, err
	}
	return s.spaceCommands.ReplaceSpaceAccessPolicy(ctx, actor, spaceID, input)
}

func (s *Store) SubmitSpaceAccessRequest(ctx context.Context, actor Principal, spaceID, idempotencyKey string, input SubmitSpaceAccessRequestInput) (SpaceAccessRequest, error) {
	if err := s.requireSpaceCommand(); err != nil {
		return SpaceAccessRequest{}, err
	}
	return s.spaceCommands.SubmitSpaceAccessRequest(ctx, actor, spaceID, idempotencyKey, input)
}

func (s *Store) DecideSpaceAccessRequest(ctx context.Context, actor Principal, spaceID, requestID string, input DecideSpaceAccessRequestInput) (SpaceAccessRequest, error) {
	if err := s.requireSpaceCommand(); err != nil {
		return SpaceAccessRequest{}, err
	}
	return s.spaceCommands.DecideSpaceAccessRequest(ctx, actor, spaceID, requestID, input)
}

func (s *Store) ReplaceSpaceDepartmentGrants(ctx context.Context, actor Principal, spaceID string, input SpaceDepartmentGrantsInput) (SpaceDepartmentGrants, error) {
	if err := s.requireSpaceCommand(); err != nil {
		return SpaceDepartmentGrants{}, err
	}
	return s.spaceCommands.ReplaceSpaceDepartmentGrants(ctx, actor, spaceID, input)
}

func (s *Store) CreateSpaceUserGroup(ctx context.Context, actor Principal, spaceID string, input CreateTenantPermissionGroupInput) (TenantPermissionGroup, error) {
	if err := s.requireSpaceCommand(); err != nil {
		return TenantPermissionGroup{}, err
	}
	return s.spaceCommands.CreateSpaceUserGroup(ctx, actor, spaceID, input)
}

func (s *Store) UpdateSpaceUserGroup(ctx context.Context, actor Principal, spaceID, groupID string, input UpdateTenantPermissionGroupInput) (TenantPermissionGroup, error) {
	if err := s.requireSpaceCommand(); err != nil {
		return TenantPermissionGroup{}, err
	}
	return s.spaceCommands.UpdateSpaceUserGroup(ctx, actor, spaceID, groupID, input)
}

func (s *Store) ReplaceSpaceBusinessLineNodeGrants(ctx context.Context, actor Principal, spaceID, lineID string, input ReplaceBusinessLineNodeGrantsInput) (BusinessLineNodeGrants, error) {
	if err := s.requireSpaceCommand(); err != nil {
		return BusinessLineNodeGrants{}, err
	}
	return s.spaceCommands.ReplaceSpaceBusinessLineNodeGrants(ctx, actor, spaceID, lineID, input)
}

func (s *Store) ReplaceSpaceBusinessLines(ctx context.Context, actor Principal, spaceID string, input ReplaceBusinessLineDirectoryInput) (BusinessLineDirectory, error) {
	if err := s.requireSpaceCommand(); err != nil {
		return BusinessLineDirectory{}, err
	}
	return s.spaceCommands.ReplaceSpaceBusinessLines(ctx, actor, spaceID, input)
}
