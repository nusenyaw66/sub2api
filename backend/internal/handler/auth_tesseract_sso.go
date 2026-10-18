package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	dbuser "github.com/Wei-Shaw/sub2api/ent/user"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

const (
	tesseractSSODefaultTTLSeconds  = 300
	tesseractSSODefaultEmailDomain = "sso.tssrct.us"
	tesseractSSODefaultLogoutURL   = "https://tssrct.us/api-access/"
	tesseractSSOFrontendCallback   = "/auth/callback"
)

// TesseractSSOHandoff accepts the signed dashboard redirect from tssrct.us.
//
//	GET /api/v1/auth/sso/tesseract/handoff?cid={internal_id}&ts={unix}&sig={hex}
//
// sig is HMAC-SHA256 of "cid.ts" using the shared HANDOFF_SECRET. A valid
// token logs in the Sub2API user whose email is {cid}@{email_domain}.
// Set that user's username to the Tesseract user_id; the dashboard header
// shows the username. A username equal to cid is still accepted.
func (h *AuthHandler) TesseractSSOHandoff(c *gin.Context) {
	secret := ""
	ttlSeconds := tesseractSSODefaultTTLSeconds
	if h != nil && h.cfg != nil {
		secret = strings.TrimSpace(h.cfg.TesseractSSO.HandoffSecret)
		if h.cfg.TesseractSSO.TokenTTLSeconds > 0 {
			ttlSeconds = h.cfg.TesseractSSO.TokenTTLSeconds
		}
	}
	if secret == "" {
		response.NotFound(c, "tesseract sso is not configured")
		return
	}

	cid := strings.TrimSpace(c.Query("cid"))
	ts := strings.TrimSpace(c.Query("ts"))
	sig := strings.TrimSpace(c.Query("sig"))
	if err := verifyTesseractHandoff(secret, cid, ts, sig, time.Now(), time.Duration(ttlSeconds)*time.Second); err != nil {
		h.redirectTesseractSSOError(c, "invalid_handoff", tesseractHandoffPublicMessage(err))
		return
	}

	user, err := h.lookupTesseractCustomer(c.Request.Context(), cid)
	if err != nil {
		if errors.Is(err, service.ErrUserNotFound) {
			h.redirectTesseractSSOError(c, "user_not_provisioned", h.tesseractUserNotProvisionedMessage(cid))
			return
		}
		h.redirectTesseractSSOError(c, "lookup_failed", "Could not look up the Sub2API user for this customer.")
		return
	}
	if err := ensureLoginUserActive(user); err != nil {
		h.redirectTesseractSSOError(c, "user_inactive", "This Sub2API user is not active.")
		return
	}
	if err := h.ensureBackendModeAllowsUser(c.Request.Context(), user); err != nil {
		h.redirectTesseractSSOError(c, "login_blocked", "Sign-in is not available for this user.")
		return
	}

	h.authService.RecordSuccessfulLogin(c.Request.Context(), user.ID)
	tokenPair, err := h.authService.GenerateTokenPair(c.Request.Context(), user, "")
	if err != nil {
		h.redirectTesseractSSOError(c, "token_failed", "Could not start the Sub2API session.")
		return
	}

	fragment := url.Values{}
	fragment.Set("access_token", tokenPair.AccessToken)
	fragment.Set("refresh_token", tokenPair.RefreshToken)
	fragment.Set("expires_in", fmt.Sprintf("%d", tokenPair.ExpiresIn))
	fragment.Set("token_type", "Bearer")
	fragment.Set("redirect", "/dashboard")
	if logoutURL := h.tesseractLogoutURL(); logoutURL != "" {
		fragment.Set("logout_url", logoutURL)
	}
	redirectWithFragment(c, h.tesseractFrontendCallback(c), fragment)
}

func (h *AuthHandler) tesseractEmailDomain() string {
	domain := tesseractSSODefaultEmailDomain
	if h != nil && h.cfg != nil {
		if configured := strings.Trim(strings.TrimSpace(h.cfg.TesseractSSO.EmailDomain), "@"); configured != "" {
			domain = configured
		}
	}
	return strings.ToLower(domain)
}

func (h *AuthHandler) tesseractUserNotProvisionedMessage(cid string) string {
	return fmt.Sprintf(
		"No Sub2API user is provisioned for this customer. Set the email to %s@%s and the username to the Tesseract user_id.",
		strings.ToLower(strings.TrimSpace(cid)),
		h.tesseractEmailDomain(),
	)
}

func (h *AuthHandler) tesseractLogoutURL() string {
	raw := tesseractSSODefaultLogoutURL
	if h != nil && h.cfg != nil {
		if configured := strings.TrimSpace(h.cfg.TesseractSSO.LogoutURL); configured != "" {
			raw = configured
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return tesseractSSODefaultLogoutURL
	}
	if u.Scheme != "" && !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return tesseractSSODefaultLogoutURL
	}
	return u.String()
}

func (h *AuthHandler) tesseractFrontendCallback(c *gin.Context) string {
	if h != nil && h.settingSvc != nil {
		if base := strings.TrimRight(strings.TrimSpace(h.settingSvc.GetFrontendURL(c.Request.Context())), "/"); base != "" {
			return base + tesseractSSOFrontendCallback
		}
	}
	return tesseractSSOFrontendCallback
}

func (h *AuthHandler) redirectTesseractSSOError(c *gin.Context, code, message string) {
	redirectOAuthError(c, h.tesseractFrontendCallback(c), code, message, message)
}

func (h *AuthHandler) lookupTesseractCustomer(ctx context.Context, cid string) (*service.User, error) {
	if h == nil || h.userService == nil {
		return nil, service.ErrUserNotFound
	}
	email := strings.ToLower(cid) + "@" + h.tesseractEmailDomain()
	user, err := h.userService.GetByEmail(ctx, email)
	if err == nil {
		return user, nil
	}
	if !errors.Is(err, service.ErrUserNotFound) {
		return nil, err
	}

	client := h.entClient()
	if client == nil {
		return nil, service.ErrUserNotFound
	}
	rows, err := client.User.Query().Where(dbuser.UsernameEQ(cid)).Limit(2).All(ctx)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, service.ErrUserNotFound
	}
	if len(rows) > 1 {
		return nil, infraerrors.Conflict("TESSERACT_CID_AMBIGUOUS", "multiple users share this tesseract customer id")
	}
	return h.userService.GetByID(ctx, rows[0].ID)
}

type tesseractHandoffFailure string

func (e tesseractHandoffFailure) Error() string { return string(e) }

const (
	errTesseractHandoffMalformed = tesseractHandoffFailure("malformed")
	errTesseractHandoffExpired   = tesseractHandoffFailure("expired")
	errTesseractHandoffSignature = tesseractHandoffFailure("invalid_signature")
)

func tesseractHandoffPublicMessage(err error) string {
	switch {
	case errors.Is(err, errTesseractHandoffExpired):
		return "This dashboard link has expired. Open the dashboard again from tssrct.us."
	default:
		return "This dashboard link is not valid. Open the dashboard again from tssrct.us."
	}
}

// verifyTesseractHandoff checks the token tssrct.us builds in lib/upstream.php:
// HMAC-SHA256(cid + "." + ts, secret), hex-encoded, within ttl seconds.
func verifyTesseractHandoff(secret, cid, ts, sig string, now time.Time, ttl time.Duration) error {
	if !tesseractCustomerIDPattern(cid) || !tesseractUnixTimestamp(ts) {
		return errTesseractHandoffMalformed
	}
	issued, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return errTesseractHandoffMalformed
	}
	if ttl <= 0 {
		ttl = tesseractSSODefaultTTLSeconds * time.Second
	}
	delta := now.Unix() - issued
	if delta < 0 {
		delta = -delta
	}
	if time.Duration(delta)*time.Second > ttl {
		return errTesseractHandoffExpired
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(cid + "." + ts))
	expected := mac.Sum(nil)
	got, err := hex.DecodeString(sig)
	if err != nil || len(got) != len(expected) || !hmac.Equal(expected, got) {
		return errTesseractHandoffSignature
	}
	return nil
}

func tesseractCustomerIDPattern(cid string) bool {
	if len(cid) < 16 || len(cid) > 64 {
		return false
	}
	for _, r := range cid {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'f':
		case r >= 'A' && r <= 'F':
			return false
		default:
			return false
		}
	}
	return true
}

func tesseractUnixTimestamp(ts string) bool {
	if ts == "" || len(ts) > 12 {
		return false
	}
	for _, r := range ts {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
