package agent

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/qiangli/outpost/internal/agent/conf"
)

const profileServingHeader = "X-Periscope-Serving"
const profileServingStamp = "profile-variant"

// Only an SSO-enabled per-app mount on the local console has this route.
// The console additionally checks the app's operator-owned circle binding.
func isLocalProfileMount(target *url.URL, app string) bool {
	return target != nil && conf.IsLocalProfileMount(target.Scheme, target.Hostname(), target.Path, app)
}

func profileVariantPath(path string) bool {
	return path == "/variant/read" || path == "/variant/object"
}

func admitProfileServing(r *http.Request, rest, secret string) bool {
	return secret != "" && ViaTunnelIngress(r.Context()) &&
		r.Header.Get(profileServingHeader) == profileServingStamp && r.URL.RawQuery == "" &&
		(rest == "/variant/read" && r.Method == http.MethodPost ||
			rest == "/variant/object" && r.Method == http.MethodGet)
}

type profileServingKey struct{}

func signProfileServing(r *http.Request, secret string) {
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	payload := profileServingStamp + "\n" + r.Method + "\n" + r.URL.Path + "\n" + r.Header.Get("X-Forwarded-Prefix") + "\n" + ts
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(payload))
	r.Header.Set("X-Outpost-Identity-Sig", hex.EncodeToString(mac.Sum(nil)))
	r.Header.Set("X-Outpost-Identity-Ts", ts)
}
