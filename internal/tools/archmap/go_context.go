package archmap

import (
	"path"
	"strings"
	"unicode"
)

// The rules describe target ownership at the frozen baseline. More specific
// cross-domain orchestrators and record subdomains precede the general rules.
// The fallback identifies legacy shared files for review during extraction.
var goContextRules = []struct {
	context  string
	prefixes []string
}{
	{"platform", []string{"migrate", "runtime_schema", "system_id"}},
	{"authz", []string{
		"administration_authorization", "authorization_http_routes", "permissions_document", "principal_authorization",
		"project_locked_scope", "complete_project_authority", "record_access", "record_action_access", "record_public_access",
		"record_recycle_access", "record_visibility_audience", "work_item_action_policy", "work_item_visibility_rules",
		"plan_topology_authorization", "notification_authorization", "metric_authorization",
	}},
	{"importexport", []string{"record_import", "record_export"}},
	{"review", []string{
		"record_review", "record_node_conclusion", "record_node_deliverable", "project_node_conclusion",
		"project_node_review", "project_review", "review_",
	}},
	{"planning", []string{
		"holiday_calendar", "platform_holiday_calendar", "record_plan", "record_schedule", "record_node_dynamic_plan",
		"record_node_late_markers", "record_node_personal_plan", "record_node_task", "record_node_work_time",
		"record_creation_cross_project_date_rules", "record_create_date_rule_pending", "record_milestone_deadline",
		"planning_teams", "project_schedule_view", "project_plan_deliverables", "project_node_schedule_rules",
		"project_node_resources", "project_task_resources", "project_cross_project", "cross_project_plan",
		"cross_project_node_start_worker", "task_dependency", "task_template_date_rules_runtime", "task_template_schedule",
		"tenant_work_calendar", "work_calendar", "work_item_overall_schedule", "work_time_", "my_work", "schedule",
	}},
	{"notification", []string{
		"comment_mention_notifications", "follower_notification", "member_notification", "member_review_issue_notifications",
		"member_record_import_notifications", "member_metric_digest", "notification_", "record_node_notification_intent",
	}},
	{"openplatform", []string{"application", "event_subscription", "webhook"}},
	{"eventkit", []string{"event_projection", "event_pipeline", "event_relay", "events", "access_log"}},
	{"automation", []string{"automation"}},
	{"crossspace", []string{"cross_space", "project_cross_space", "record_create_cross_space"}},
	{"search", []string{"search", "global_search", "recent_search"}},
	{"views", []string{
		"metric_", "panorama_", "project_view", "project_tree_view", "record_detail_metric_chart", "record_tree_",
		"record_related_view", "related_view_source", "record_link_view", "detail_metric_chart", "project_detail_metric_chart",
		"project_related_view", "fixed_views", "template_views", "view_", "views",
	}},
	{"identity", []string{"tenant_", "member_", "opaque_credentials", "organization_", "password_logins", "permission_group"}},
	{"definition", []string{
		"business_line", "builtin_templates", "compound_field", "config_", "configuration", "field_", "formula_configuration",
		"node_assignee_defaults", "project_", "record_hierarchy_configuration", "record_schema", "record_flow_version",
		"role_appearance", "role_default_rules", "space_", "spaces", "task_template_model", "task_template_node", "task_templates",
		"template_simulation", "work_item_type_reuse", "workflow_selection_rules",
	}},
	{"workitem", []string{"record", "cross_project_record", "link", "collaboration", "pinned_attachment", "work_item_"}},
}

func goFileContext(file string) string {
	name := strings.TrimSuffix(path.Base(file), ".go")
	for _, rule := range goContextRules {
		for _, prefix := range rule.prefixes {
			if strings.HasPrefix(name, prefix) {
				return rule.context
			}
		}
	}
	return "composition"
}

func goDeclarationContext(file, name string) string {
	owner := goFileContext(file)
	switch file {
	case "internal/store/platform_holiday_calendar.go":
		switch name {
		case "requirePlatformAdmin":
			return "authz"
		case "GrantPlatformAdmin":
			return "identity"
		}
	case "internal/store/record_query_sql.go":
		switch name {
		case "recordFieldReadableSQL", "recordQueryFieldReadableSQL":
			return "authz"
		}
	case "internal/store/store.go", "internal/store/model.go", "internal/api/server.go", "internal/api/configuration.go":
		// These files mix composition, transport, and business symbols.
		topic := goSnakeCase(name)
		switch topic {
		case "project", "projects", "workspace":
			return "definition"
		case "principal", "authenticate", "authorize":
			return "authz"
		}
		for _, verb := range []string{"create_", "update_", "delete_", "restore_", "require_", "load_", "list_"} {
			topic = strings.TrimPrefix(topic, verb)
		}
		if candidate := goFileContext(topic + ".go"); candidate != "composition" {
			return candidate
		}
	}
	return owner
}

func goSnakeCase(name string) string {
	runes := []rune(name)
	var result strings.Builder
	for i, ch := range runes {
		if i > 0 && unicode.IsUpper(ch) && (unicode.IsLower(runes[i-1]) || i+1 < len(runes) && unicode.IsLower(runes[i+1])) {
			result.WriteByte('_')
		}
		result.WriteRune(unicode.ToLower(ch))
	}
	return result.String()
}
