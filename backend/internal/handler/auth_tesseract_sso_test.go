//go:build unit

package handler

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestVerifyTesseractHandoffMatchesPHP(t *testing.T) {
	const secret = "shared-secret"
	const cid = "5e1ddf373254a70bdb6320ef57e4a8da"
	ts := "1700000000"
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(cid + "." + ts))
	sig := hex.EncodeToString(mac.Sum(nil))

	now := time.Unix(1700000000, 0)
	require.NoError(t, verifyTesseractHandoff(secret, cid, ts, stringsToUpper(sig), now, 300*time.Second))
	require.ErrorIs(t, verifyTesseractHandoff(secret, cid, ts, sig, now.Add(301*time.Second), 300*time.Second), errTesseractHandoffExpired)
	require.ErrorIs(t, verifyTesseractHandoff(secret, cid, ts, "0000000000000000000000000000000000000000000000000000000000000000", now, 300*time.Second), errTesseractHandoffSignature)
	require.ErrorIs(t, verifyTesseractHandoff(secret, "not-hex", ts, sig, now, 300*time.Second), errTesseractHandoffMalformed)
	require.ErrorIs(t, verifyTesseractHandoff(secret, cid, "nope", sig, now, 300*time.Second), errTesseractHandoffMalformed)
}

func TestTesseractSSOHandoffDisabledWithoutSecret(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &AuthHandler{cfg: &config.Config{}}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/sso/tesseract/handoff?cid=5e1ddf373254a70bdb6320ef57e4a8da&ts=1&sig=ab", nil)

	h.TesseractSSOHandoff(c)

	require.Equal(t, http.StatusNotFound, recorder.Code)
	require.Empty(t, recorder.Header().Get("Location"))
}

func TestTesseractSSOHandoffRejectsBadSignature(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &AuthHandler{cfg: &config.Config{TesseractSSO: config.TesseractSSOConfig{
		HandoffSecret:   "shared-secret",
		TokenTTLSeconds: 300,
	}}}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/sso/tesseract/handoff?cid=5e1ddf373254a70bdb6320ef57e4a8da&ts="+ts+"&sig="+hex.EncodeToString(make([]byte, 32)), nil)

	h.TesseractSSOHandoff(c)

	require.Equal(t, http.StatusFound, recorder.Code)
	location := recorder.Header().Get("Location")
	require.Contains(t, location, "/auth/callback#")
	require.Contains(t, location, "error=invalid_handoff")
	require.NotContains(t, location, "access_token=")
}

func TestTesseractLogoutURLDefaultsAndOverrides(t *testing.T) {
	defaultHandler := &AuthHandler{cfg: &config.Config{}}
	require.Equal(t, "https://tssrct.us/api-access/", defaultHandler.tesseractLogoutURL())

	overrideHandler := &AuthHandler{cfg: &config.Config{TesseractSSO: config.TesseractSSOConfig{
		LogoutURL: "http://127.0.0.1:8090/api-access/",
	}}}
	require.Equal(t, "http://127.0.0.1:8090/api-access/", overrideHandler.tesseractLogoutURL())

	unsafeHandler := &AuthHandler{cfg: &config.Config{TesseractSSO: config.TesseractSSOConfig{
		LogoutURL: "javascript:alert(1)",
	}}}
	require.Equal(t, "https://tssrct.us/api-access/", unsafeHandler.tesseractLogoutURL())
}

func stringsToUpper(value string) string {
	out := make([]byte, len(value))
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c >= 'a' && c <= 'z' {
			c = c - 'a' + 'A'
		}
		out[i] = c
	}
	return string(out)
}
