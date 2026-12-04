package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cto-up/core-lib/api/helpers"
	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/humancheck"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/cto-up/core-lib/pkg/shared/util"
)

const (
	// A class signing up together shares one network.
	networkMaxAddresses  = 30
	networkWindowSeconds = 3600
)

// tooManyAddressesError is a network over its hourly number of addresses.
type tooManyAddressesError struct{ retryAfter time.Duration }

func (e *tooManyAddressesError) Error() string {
	return "too many addresses were typed from this network"
}

// publicMailGuard stands before every public form that makes the platform
// write to an address somebody typed (office#503): invented addresses bounce,
// and the provider suspends a sender over a few percent of bounces.
type publicMailGuard interface {
	challenge() (humancheck.Challenge, error)
	useProof(ctx context.Context, proof string) error
	claimNetwork(ctx context.Context, clientIP, email string) error
	canReceive(ctx context.Context, email string) bool
	stopped(ctx context.Context) (bool, error)
}

type mailGuard struct {
	store     *db.Store
	reachable func(ctx context.Context, domain string) (bool, error)
}

func newMailGuard(store *db.Store) *mailGuard {
	return &mailGuard{store: store, reachable: mailer.DomainReceivesMail}
}

func (g *mailGuard) challenge() (humancheck.Challenge, error) {
	key, err := config.MailRecipientKey()
	if err != nil {
		return humancheck.Challenge{}, err
	}
	return humancheck.New(key, time.Now())
}

func (g *mailGuard) useProof(ctx context.Context, proof string) error {
	key, err := config.MailRecipientKey()
	if err != nil {
		return err
	}
	id, expires, err := humancheck.Verify(key, proof, time.Now())
	if err != nil {
		return err
	}
	if err := g.store.PurgeHumanChecksUsed(ctx); err != nil {
		return err
	}
	n, err := g.store.UseHumanCheck(ctx, repository.UseHumanCheckParams{ID: id, ExpiresAt: expires})
	if err != nil {
		return err
	}
	if n == 0 {
		return humancheck.ErrInvalid
	}
	return nil
}

// claimNetwork counts the distinct addresses typed from the client's network;
// one typed before passes again.
func (g *mailGuard) claimNetwork(ctx context.Context, clientIP, email string) error {
	key, err := config.MailRecipientKey()
	if err != nil {
		return err
	}
	network, err := util.KeyedHash(key, "", "public-mail-network", networkOf(clientIP))
	if err != nil {
		return err
	}
	address, err := util.KeyedHash(key, "", "public-mail-network", email)
	if err != nil {
		return err
	}
	tx, err := g.store.ConnPool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := g.store.Queries.WithTx(tx)
	if err := q.LockPublicMailNetwork(ctx, network); err != nil {
		return err
	}
	if err := q.PurgePublicMailNetworks(ctx, networkWindowSeconds); err != nil {
		return err
	}
	rows, err := q.ListPublicMailNetwork(ctx, repository.ListPublicMailNetworkParams{
		NetworkHash: network, WindowSeconds: networkWindowSeconds,
	})
	if err != nil {
		return err
	}
	for _, r := range rows {
		if bytes.Equal(r.EmailHash, address) {
			return tx.Commit(ctx)
		}
	}
	if len(rows) >= networkMaxAddresses {
		return &tooManyAddressesError{retryAfter: time.Until(rows[0].FirstAt.Add(networkWindowSeconds * time.Second))}
	}
	if err := q.AddPublicMailNetwork(ctx, repository.AddPublicMailNetworkParams{NetworkHash: network, EmailHash: address}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// canReceive is false only when the domain surely receives no mail.
func (g *mailGuard) canReceive(ctx context.Context, email string) bool {
	ok, err := g.reachable(ctx, email[strings.LastIndex(email, "@")+1:])
	return ok || err != nil
}

// stopped is the platform's sender writing to no new address (office#504).
func (g *mailGuard) stopped(ctx context.Context) (bool, error) {
	s, err := g.store.GetMailSender(ctx)
	return s.StoppedAt.Valid, err
}

// networkOf is the address itself for IPv4 and its /64 for IPv6, which one
// subscriber owns whole.
func networkOf(clientIP string) string {
	addr, err := netip.ParseAddr(clientIP)
	if err != nil {
		return clientIP
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return addr.String()
	}
	prefix, err := addr.WithZone("").Prefix(64)
	if err != nil {
		return clientIP
	}
	return prefix.String()
}

// GetAuthChallenge implements core.ServerInterface.
func (uh *UserHandler) GetAuthChallenge(c *gin.Context) {
	ch, err := uh.mailGuard.challenge()
	if err != nil {
		logger := util.GetLoggerFromCtx(c.Request.Context())
		logger.Err(err).Msg("Failed to issue a check against bots")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, core.AuthChallenge{
		Salt: ch.Salt, Challenge: ch.Challenge, Signature: ch.Signature, MaxNumber: ch.MaxNumber,
	})
}

// guardPublicMail answers the request and returns false when no email may
// leave for it. newAddress is a form that creates the account, where the
// address may be invented; a password reset writes to known accounts only.
func (uh *UserHandler) guardPublicMail(c *gin.Context, proof *string, email string, newAddress bool) bool {
	ctx := c.Request.Context()
	logger := util.GetLoggerFromCtx(ctx)
	given := ""
	if proof != nil {
		given = *proof
	}
	if err := uh.mailGuard.useProof(ctx, given); err != nil {
		if errors.Is(err, humancheck.ErrInvalid) {
			c.JSON(http.StatusBadRequest, gin.H{"code": "check_failed", "message": "The check against bots failed. Reload the page and try again."})
			return false
		}
		logger.Err(err).Msg("Failed to verify the check against bots")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return false
	}
	if newAddress {
		stopped, err := uh.mailGuard.stopped(ctx)
		if err != nil {
			logger.Err(err).Msg("Failed to read the state of the platform's sender")
			c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
			return false
		}
		if stopped {
			c.JSON(http.StatusServiceUnavailable, gin.H{"code": "sign_up_paused", "message": "Sign-up is paused. Try again later."})
			return false
		}
	}
	if newAddress && !uh.mailGuard.canReceive(ctx, email) {
		c.JSON(http.StatusBadRequest, gin.H{"code": "address_unreachable", "message": "We can't write to this address. Is it spelled right?"})
		return false
	}
	err := uh.mailGuard.claimNetwork(ctx, c.ClientIP(), email)
	var tooMany *tooManyAddressesError
	if errors.As(err, &tooMany) {
		minutes := int(math.Ceil(tooMany.retryAfter.Minutes()))
		logger.Warn().Msg("Public email form: too many addresses from one network")
		c.Header("Retry-After", fmt.Sprint(minutes*60))
		c.JSON(http.StatusTooManyRequests, gin.H{
			"code": "too_many_addresses", "retryAfterMinutes": minutes,
			"message": fmt.Sprintf("Too many requests from your network. Try again in %d minutes.", minutes),
		})
		return false
	}
	if err != nil {
		logger.Err(err).Msg("Failed to count the addresses of a network")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return false
	}
	return true
}
