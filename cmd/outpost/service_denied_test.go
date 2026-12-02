package main

import (
	"strings"
	"testing"
)

func TestRegistrationDeniedNamesTheAccountToRunAs(t *testing.T) {
	const denied = "Register-ScheduledTask : Access is denied.\r\n    + FullyQualifiedErrorId : HRESULT 0x80070005,Register-ScheduledTask"
	const retry = "outpost.exe service install"
	for _, tt := range []struct {
		name, out, target, current, owner string
		want                              []string
	}{
		{"another account holds the registration", denied, `PC\blake`, `PC\blake`, `PC\avery`,
			[]string{"access denied", `registered by PC\avery`, `you are PC\blake`, `run this as PC\avery`, "only by the account that made it", retry}},
		{"registering for another account", denied, `avery`, `PC\blake`, "",
			[]string{"access denied", `run this as avery`, `you are PC\blake`, "only its own service", retry}},
		{"owner hidden from this account", denied, `PC\blake`, `PC\blake`, "",
			[]string{"access denied", "run this as the account that installed outpost first", retry}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := registrationDeniedError(tt.out, tt.target, tt.current, tt.owner, retry)
			if err == nil {
				t.Fatal("no error for an access-denied registration")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error missing %q:\n%v", want, err)
				}
			}
		})
	}
	if err := registrationDeniedError("The task XML is malformed.", "avery", "blake", "", retry); err != nil {
		t.Fatalf("a failure that is not access denied was explained as one: %v", err)
	}
}

func TestSameOSUser(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want bool
	}{
		{`PC\Avery`, "avery", true},
		{"avery", "AVERY", true},
		{`PC\avery`, `PC\avery`, true},
		{`PC\avery`, `CORP\avery`, false},
		{"avery", "blake", false},
	} {
		if got := sameOSUser(tt.a, tt.b); got != tt.want {
			t.Errorf("sameOSUser(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}
