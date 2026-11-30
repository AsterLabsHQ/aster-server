package store

import (
	"context"
	"database/sql"
)

func applyAutomationRecordAction(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, configRevision int64,
	source Record, action AutomationAction, notificationOrigin automationNotificationNodeOrigin, dryRun bool,
	recipientPreview *[]AutomationNotificationRecipientResolution) (Record, error) {
	identity := actor.automation
	if identity == nil || identity.tx != tx || identity.projectID != projectID ||
		(!dryRun && (!identity.installationLocked || identity.runID == "")) {
		return Record{}, automationAuthorityUnavailable()
	}
	if configRevision < 1 {
		return Record{}, conflict("project_unpublished", "项目配置尚未发布")
	}
	if identity.projectRevision != configRevision {
		return Record{}, conflict("stale_config_revision", "自动化执行时项目配置已更新")
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return Record{}, err
	}
	switch action.Kind {
	case automationTransitionStatus:
		return applyAutomationStatusTransition(ctx, access, configRevision, source, action, dryRun)
	case automationSendNotification:
		return Record{}, applyAutomationNotification(ctx, access, source, action, notificationOrigin, dryRun, recipientPreview)
	case automationSendChannelMessage:
		return Record{}, enqueueNotificationChannelDelivery(ctx, access, source, action, dryRun)
	case "set_fields":
		if len(action.Values) == 0 {
			return Record{}, invalidAutomationDefinition("设置字段须填写目标字段及值")
		}
		input, err := normalizeRecordUpdate(actor, UpdateRecordInput{Revision: source.Revision, Values: action.Values})
		if err != nil {
			return Record{}, err
		}
		return updateRecordInTransaction(ctx, access, configRevision, source.ID, input, dryRun)
	case "create_record":
		if err := access.requireVisible(ctx, source.ID); err != nil {
			return Record{}, err
		}
		if source.ArchivedAt != nil {
			return Record{}, missing("record_not_found", "工作项不存在或无法访问")
		}
		title, err := normalizeTitle(action.Title)
		if err != nil {
			return Record{}, err
		}
		input := CreateRecordInput{TypeID: action.TypeID, Title: title, Values: action.Values}
		if dryRun {
			creation, err := prepareRecordCreation(ctx, tx, access, actor, projectID, configRevision, input, false)
			if err != nil {
				return Record{}, err
			}
			if err := access.checkAutomationRecordAudience(ctx, creation.Record); err != nil {
				return Record{}, err
			}
			remaining := maxGeneratedPlanDeliverables
			if err := validateAutomationPlanDeliverables(ctx, access, creation, &remaining); err != nil {
				return Record{}, err
			}
			return access.projectRecord(ctx, creation.Record)
		}
		record, err := createRecordInTransaction(ctx, tx, access, actor, projectID, configRevision, input)
		if err != nil {
			return Record{}, err
		}
		changed, err := reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, record.ID)
		if err != nil {
			return Record{}, err
		}
		if len(changed) != 0 {
			record, err = findRecord(ctx, tx, actor.TenantID, projectID, record.ID)
			if err != nil {
				return Record{}, err
			}
		}
		return access.projectRecord(ctx, record)
	default:
		return Record{}, invalidAutomationDefinition("请选择可用的自动化动作")
	}
}

func automationActionSkipped(reason string) bool {
	return reason == automationTransitionSourceMismatchCode || reason == automationNotificationNoRecipientsCode ||
		reason == automationNotificationSourceNodeMismatchCode
}
