package handlers

import (
	"github.com/cto-up/core-lib/api/health"
	core "github.com/cto-up/core-lib/pkg/core/api"
	config "github.com/cto-up/core-lib/pkg/core/config/api"
	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	access "github.com/cto-up/core-lib/pkg/shared/service"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Handlers struct {
	*config.GlobalConfigHandler
	*config.TenantConfigHandler
	*health.HealthHandler
	*core.TenantHandler
	*core.UserHandler
	*core.UserAdminHandler
	*core.UserSuperAdminHandler
	*core.ClientApplicationHandler
	*core.TranslationHandler
	*core.RecoveryHandler
	*core.MFAHandler
	*core.TenantMembershipHandler
	*core.MembershipLifecycleHandler
	*core.PersonalDataAccessHandler
	*core.PendingDeletionsHandler
	*core.AgentUserHandler
	*core.EmailDeliveryHandler
	*core.ActivityHandler
	*core.MailSenderHandler
	*core.OrganizationEmailHandler
}

func CreateCoreHandlers(connPool *pgxpool.Pool, authClientPool auth.AuthProvider, multiTenantService *access.MultitenantService, clientAppService *access.ClientApplicationService) Handlers {
	store := db.NewStore(connPool)
	handlers := Handlers{
		GlobalConfigHandler:      config.NewGlobalConfigHandler(store, authClientPool),
		TenantConfigHandler:      config.NewTenantConfigHandler(store, authClientPool),
		HealthHandler:            health.NewHealthHandler(store),
		TenantHandler:            core.NewTenantHandler(store, authClientPool, multiTenantService),
		UserHandler:              core.NewUserHandler(store, authClientPool),
		UserAdminHandler:         core.NewUserAdminHandler(store, authClientPool),
		UserSuperAdminHandler:    core.NewUserSuperAdminHandler(store, authClientPool),
		ClientApplicationHandler: core.NewClientApplicationHandler(store, clientAppService),
		TranslationHandler:       core.NewTranslationHandler(store),
		RecoveryHandler:          core.NewRecoveryHandler(authClientPool),
		MFAHandler:               core.NewMFAHandler(authClientPool),
		// Self-service membership lifecycle (ADR 040): the "me" membership
		// reads and the invitation answers, plus leaving and closing an account.
		TenantMembershipHandler:    core.NewTenantMembershipHandler(store, authClientPool),
		MembershipLifecycleHandler: core.NewMembershipLifecycleHandler(store, authClientPool),
		PersonalDataAccessHandler:  core.NewPersonalDataAccessHandler(store),
		PendingDeletionsHandler:    core.NewPendingDeletionsHandler(store),
		AgentUserHandler:           core.NewAgentUserHandler(store),
		EmailDeliveryHandler:       core.NewEmailDeliveryHandler(store),
		ActivityHandler:            core.NewActivityHandler(store),
		MailSenderHandler:          core.NewMailSenderHandler(store),
		OrganizationEmailHandler:   core.NewOrganizationEmailHandler(store),
	}
	return handlers
}
