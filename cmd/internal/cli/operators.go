package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

func (cmd invocation) runOperator(processContext, ctx context.Context, cfg conf.Config, resources *data.Resources) error {
	args := cmd.args
	switch cmd.name {
	case "migrate":
		migrationContext, cancelMigration := context.WithTimeout(processContext, cfg.Migrate.Timeout)
		defer cancelMigration()
		return wireSchema(resources).Migrate(migrationContext, cmd.recovery, cmd.confirmedOID)
	case "seed-demo":
		return wireSchema(resources).SeedDemo(ctx, cfg.HTTP.TenantAddresses.Single())
	case "search-reindex":
		indexed, err := wireSearch(resources).ReindexSearch(processContext, cmd.reindexProject)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stdout, "search reindex: projects=%d records=%d catalog=%d\n", indexed.Projects, indexed.Records, indexed.Catalog)
		return nil
	case "create-tenant":
		identities := wireIdentity(resources)
		input := identity.CreateTenantInput{Slug: args[1], Name: args[2], OwnerName: args[6], SingleTenant: cfg.HTTP.TenantAddresses.Single()}
		if args[3] == "--owner-email" {
			input.OwnerEmail = args[4]
		} else {
			input.OwnerLogin = args[4]
		}
		created, err := identities.CreateTenant(ctx, input)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stdout, "tenant: %s\nmember: %s\n", created.TenantID, created.MemberID)
		return printPasswordSetup(ctx, os.Stdout, identities, cfg.HTTP.TenantAddresses, created.Setup)
	case "issue-password-setup":
		identities := wireIdentity(resources)
		var setup identitybiz.PasswordSetup
		var err error
		if args[1] == "--tenant" {
			setup, err = identities.OperatorPasswordSetup(ctx, args[2], args[4])
		} else {
			setup, err = identities.OperatorPersonalPasswordSetup(ctx, strings.TrimPrefix(args[1], "--"), args[2])
		}
		if err != nil {
			return err
		}
		return printPasswordSetup(ctx, os.Stdout, identities, cfg.HTTP.TenantAddresses, setup)
	case "create-platform-admin":
		identities := wireIdentity(resources)
		created, err := identities.CreatePlatformAdmin(ctx, args[1], args[2])
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stdout, "account: %s\n", created.UserID)
		return printPasswordSetup(ctx, os.Stdout, identities, cfg.HTTP.TenantAddresses, created.Setup)
	case "set-account-contact":
		identities := wireIdentity(resources)
		return identities.SetAccountContact(ctx, uuid.MustParse(args[1]), strings.TrimPrefix(args[2], "--"), args[3])
	case "disable-sso-required":
		identities := wireIdentity(resources)
		return identities.OperatorDisableSSORequired(ctx, args[1])
	case "import-holidays":
		return importHolidayCalendarFile(ctx, wireHolidayImporter(resources), args[1], args[2], args[3])
	default:
		return operatorInputError("unsupported operator command")
	}
}

// The setup secret remains in the URL fragment.
func printPasswordSetup(ctx context.Context, output io.Writer, identities *identity.Service, addresses conf.TenantAddresses, setup identitybiz.PasswordSetup) error {
	if setup.Token == "" {
		return nil
	}
	origin := addresses.AccountOrigin()
	if setup.TenantID != "" {
		var err error
		origin, err = identities.OrganizationOrigin(ctx, addresses, setup.TenantID)
		if err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(output, "login: %s\npassword setup link: %s\nexpires: %s\n",
		setup.Login, conf.PasswordSetupURL(origin, setup.TenantID == "", setup.Token), setup.ExpiresAt.Format(time.RFC3339))
	return err
}
