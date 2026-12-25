//go:build !wireinject

package cli

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/go-kratos/kratos/v3"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/kafkaevents"
	"github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/internal/server/worker"
)

func externalConfig(t *testing.T) conf.Config {
	t.Helper()
	env := map[string]string{
		"ONES_DATABASE_URL":        "postgres://localhost:1/aster_wire?sslmode=disable",
		"ONES_DB_MAX_OPEN_CONNS":   "3",
		"ONES_TENANT_ADDRESS_MODE": "subdomain",
		"ONES_PRIMARY_DOMAIN":      "example.test",
		"ONES_WORKFLOW_JOBS":       "external",
	}
	cfg, err := conf.Load(conf.RoleServe, func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestWireCommandGraphs(t *testing.T) {
	cfg := externalConfig(t)
	resources, closeResources, err := wireResources(cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeResources)
	if resources.Tx.DB() != resources.DB || resources.Events == nil || resources.DB.Stats().MaxOpenConnections != 3 {
		t.Fatal("expected one configured database pool shared with the transaction manager")
	}
	client, err := wireFileClient(t.Context(), cfg)
	if err != nil || client.Store != nil {
		t.Fatalf("unconfigured file client: store=%T err=%v", client.Store, err)
	}

	cfg.Webhook.SigningKey = conf.NewSecretBytes(make([]byte, 32))
	delivery, err := wireDelivery(cfg, resources)
	if err != nil {
		t.Fatal(err)
	}
	if len(delivery) != 3 || delivery[0].Run == nil || delivery[1].Run == nil || delivery[2].Run == nil {
		t.Fatal("incomplete event delivery graph")
	}
	if start, err := wireWorkflowJobs(cfg, resources, client.Store); err != nil || start == nil {
		t.Fatalf("missing workflow runner: %v", err)
	}
	if wireSchema(resources) == nil || wireAutomation(cfg, resources, client.Store) == nil || wireIdentity(resources) == nil ||
		wireSearch(resources) == nil || wireHolidayImporter(resources) == nil {
		t.Fatal("incomplete command graph")
	}
	if n := resources.DB.Stats().OpenConnections; n != 0 {
		t.Fatalf("constructors opened %d database connections", n)
	}

	// Without SMTP settings, notification_mail is not started.
	mailSender, err := NewNotificationMailSender(cfg)
	if err != nil || mailSender != nil {
		t.Fatalf("unconfigured notification mail sender = (%v, %v), want (nil, nil)", mailSender, err)
	}
	cfg.Mail = conf.MailConfig{SMTPAddr: "127.0.0.1:2525", From: "no-reply@example.test"}
	mailSender, err = NewNotificationMailSender(cfg)
	if err != nil || mailSender == nil {
		t.Fatalf("configured notification mail sender = (%v, %v)", mailSender, err)
	}
	withSMTP, err := NewDeliveryQueues(nil, nil, cfg.Webhook.SigningKey.Bytes(), nil, nil, nil, nil, mailSender)
	if err != nil || len(withSMTP) != 4 || withSMTP[3].Name != "notification_mail" {
		t.Fatalf("queues with SMTP = %+v, %v", withSMTP, err)
	}
	withoutSMTP, err := NewDeliveryQueues(nil, nil, cfg.Webhook.SigningKey.Bytes(), nil, nil, nil, nil, nil)
	if err != nil || len(withoutSMTP) != 3 {
		t.Fatalf("queues without SMTP = %+v, %v", withoutSMTP, err)
	}
}

func TestWireCancelledBrokerStartupReturnsNoClients(t *testing.T) {
	env := map[string]string{"ONES_KAFKA_BROKERS": "127.0.0.1:1", "ONES_KAFKA_TOPIC": "aster-wire-test"}
	cfg, err := kafkaevents.LoadConfig(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if publisher, closePublisher, err := wireEventPublisher(ctx, cfg); publisher != nil || closePublisher != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancelled publisher startup, got %v", err)
	}
	if consumer, closeConsumer, err := wireEventConsumer(ctx, cfg, nil); consumer != nil || closeConsumer != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancelled consumer startup, got %v", err)
	}
}

func TestWireInvalidNotificationTemplateFailsBeforeStartup(t *testing.T) {
	cfg := externalConfig(t)
	cfg.Webhook.NotificationWorkItemURLTemplate = "http://example.test/{projectId}/{workItemId}"
	resources, cleanup, err := wireResources(cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	var validation *conf.ValidationError
	if queues, err := wireDelivery(cfg, resources); queues != nil || !errors.As(err, &validation) ||
		len(validation.Issues) != 1 || validation.Issues[0].EnvVar != "ONES_NOTIFICATION_WORK_ITEM_URL_TEMPLATE" {
		t.Fatalf("unexpected delivery startup result: %v", err)
	}
}

func TestServeSurfacesInlineDrainFailureOnEarlyReturn(t *testing.T) {
	startup := errors.New("listener unavailable")
	build := func(conf.Config, *data.Resources, filestore.Store, *slog.Logger) (*kratos.App, func(), error) {
		return kratos.New(
			kratos.BeforeStart(func(context.Context) error { return startup }),
			kratos.BeforeStop(func(context.Context) error { return worker.ErrDrainTimeout }),
		), func() {}, nil
	}
	cfg := externalConfig(t)
	cfg.Serve.InlineWorkflowJobs = true
	err := NewRunner(slog.New(slog.DiscardHandler), build).serve(cfg, nil, nil)
	if !errors.Is(err, startup) || !errors.Is(err, worker.ErrDrainTimeout) {
		t.Fatalf("lost startup or drain failure: %v", err)
	}
}

func TestServeClassifiesStartupFailures(t *testing.T) {
	for _, tc := range []struct {
		cause     error
		operation string
	}{
		{server.ErrTenantAddressMode, "check_tenant_address_mode"},
		{errors.New("invalid routes"), "register_api"},
	} {
		build := func(conf.Config, *data.Resources, filestore.Store, *slog.Logger) (*kratos.App, func(), error) {
			return nil, nil, tc.cause
		}
		err := NewRunner(slog.Default(), build).serve(conf.Config{}, nil, nil)
		var failure processFailure
		if !errors.As(err, &failure) || failure.operation != tc.operation || !errors.Is(err, tc.cause) {
			t.Fatalf("startup failure %v should be classified as %s", err, tc.operation)
		}
	}
}
