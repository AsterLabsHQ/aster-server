package server

import (
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	automationapi "github.com/AsterLabsHQ/aster-server/internal/service/automation"
	viewsapi "github.com/AsterLabsHQ/aster-server/internal/service/views"
)

func automationAuthoringValidation() automationapi.AuthoringValidation {
	return automationapi.AuthoringValidation{
		ValidateObjectProperties: validateObjectProperties,
		ValidateObjectMembers:    validateObjectMembers,
		ValidateFieldAssignments: validateFieldAssignmentsJSON,
		ValidateIdentifierList:   validatePlanningIdentifierList,
		DecodeMetricChartRef:     viewsapi.DecodeMetricChartRefJSON,
		ValidateRecipients:       configengine.ValidateAutomationNotificationRecipients,
		ValidateNotificationTemplate: func(template *notificationmodel.NotificationTemplate) error {
			return configengine.ValidateNotificationTemplate(template.Normalized(), nil, false)
		},
	}
}
