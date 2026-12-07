package store_test

import (
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/viewsfixture"
)

func viewsServiceForTest(repo *store.Store) *viewsfixture.Service {
	return store.ViewsServiceForTest(repo)
}

func viewsActorForTest(principal store.Principal) viewsfixture.Actor {
	subject, err := principal.AuthorizationSubject()
	if principal.IsApplication() && err != nil {
		installationID := principal.InstallationID
		if installationID == "" {
			installationID = "test-installation"
		}
		subject, _ = authz.NewInstallationSubject(principal.TenantID, principal.AppID, installationID)
		if principal.MemberID != "" {
			member, _ := authz.NewMemberSubject(principal.TenantID, principal.MemberID)
			subject, _ = authz.NewDelegatedSubject(subject, member)
		}
	}
	bearer, _ := principal.InstallationBearer()
	return viewsfixture.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}
