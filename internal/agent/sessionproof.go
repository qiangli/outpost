package agent

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const sessionProofHeader = "X-Outpost-Session-Proof"

type sessionProofClaims struct {
	User    string `json:"user"`
	Caller  string `json:"caller"`
	Expires int64  `json:"expires"`
}

func issueSessionProof(key []byte, user, caller string, now time.Time) (string, error) {
	if len(key) < 32 || user == "" || caller == "" {
		return "", errors.New("session proof needs a machine key, OS user and signed-in caller")
	}
	data, err := json.Marshal(sessionProofClaims{user, caller, now.Add(15 * time.Minute).Unix()})
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return base64.RawURLEncoding.EncodeToString(data) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func verifySessionProof(key []byte, token, caller string, now time.Time) error {
	if len(key) < 32 || caller == "" {
		return errors.New("machine proof key or caller missing")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return errors.New("session proof missing or malformed")
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return errors.New("session proof malformed")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return errors.New("session proof signature malformed")
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return errors.New("session proof signature invalid")
	}
	var claims sessionProofClaims
	if json.Unmarshal(data, &claims) != nil || claims.User == "" || claims.Caller != caller || claims.Expires <= now.Unix() || claims.Expires > now.Add(15*time.Minute).Unix() {
		return errors.New("session proof expired or belongs to another caller")
	}
	return nil
}
