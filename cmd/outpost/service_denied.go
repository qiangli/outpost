package main

import (
	"fmt"
	"strings"
)

// accessDenied reports whether a service manager's output is an access-denied
// refusal. Task Scheduler says "Access is denied" (HRESULT 0x80070005).
func accessDenied(out string) bool {
	out = strings.ToLower(out)
	return strings.Contains(out, "access is denied") || strings.Contains(out, "access denied") ||
		strings.Contains(out, "0x80070005")
}

// sameOSUser compares two account names. Windows names are case-insensitive
// and may or may not carry a DOMAIN\ prefix; the prefix counts only when both
// sides have one.
func sameOSUser(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	ai, bi := strings.LastIndex(a, `\`), strings.LastIndex(b, `\`)
	if ai < 0 || bi < 0 {
		a, b = a[ai+1:], b[bi+1:]
	}
	return strings.EqualFold(a, b)
}

// registrationDeniedError turns an access-denied service registration into the
// one thing to do about it. A boot or logon task belongs to the account that
// registered it; another account that is not elevated may neither replace that
// task nor register one that runs as someone else. Either way the fix is to run
// the same command as that account, so the error names it and says why.
//
// target is the account the task would run as, current the account running
// this command, owner the account that holds the existing registration ("" when
// the service manager does not reveal it). retry is the command to run as that
// account. It returns nil when out is not an access-denied refusal.
func registrationDeniedError(out, target, current, owner, retry string) error {
	if !accessDenied(out) {
		return nil
	}
	switch {
	case owner != "" && !sameOSUser(owner, current):
		return fmt.Errorf("access denied: the outpost service on this computer is registered by %s, and you are %s.\n"+
			"run this as %s (a service registration can be replaced only by the account that made it, or by an Administrator in an elevated prompt):\n  %s",
			owner, current, owner, retry)
	case target != "" && !sameOSUser(target, current):
		return runAsDeniedError(target, current, retry)
	}
	return fmt.Errorf("access denied: the outpost service could not be registered as %s.\n"+
		"Another account's registration is probably in the way (this account cannot see whose).\n"+
		"run this as the account that installed outpost first, or from an elevated prompt:\n  %s",
		current, retry)
}

// runAsDeniedError is the refusal for registering the service to run as another
// account from one that is not elevated: Task Scheduler answers access denied,
// and the fix is to run the same command as that account. installService says
// it before asking Task Scheduler; registrationDeniedError says it when Task
// Scheduler answered that way.
func runAsDeniedError(target, current, retry string) error {
	return fmt.Errorf("access denied: you are %s, registering the outpost service to run as %s.\n"+
		"run this as %s (an account that is not elevated can register only its own service; outpost uses that account's config and pairing):\n  %s",
		current, target, target, retry)
}
