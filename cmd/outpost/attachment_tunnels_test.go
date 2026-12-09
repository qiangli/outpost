package main

import (
	"testing"

	"github.com/qiangli/outpost/internal/agent/conf"
)

func TestHostTunnelTargetsTwoAttachments(t *testing.T) {
	fc := &conf.FileConfig{Attachments: []conf.SatelliteAttachment{
		{SatelliteID: "one", Endpoint: "https://one.example", Token: "one-access", Tunnel: &conf.AttachmentTunnel{AgentName: "host", ServerAddr: "one.example", ServerPort: 443, Token: "one-token", RemotePort: 7001}},
		{SatelliteID: "two", Endpoint: "https://two.example", Token: "two-fallback", Tunnel: &conf.AttachmentTunnel{AgentName: "host", ServerAddr: "two.example", ServerPort: 8443, Token: "two-token", AccessToken: "two-access", RemotePort: 7002}},
	}}
	if !fc.ApplyAttachmentTunnel() {
		t.Fatal("first attachment did not supply host identity")
	}
	targets := hostTunnelTargets(fc, &conf.Config{})
	if len(targets) != 2 || targets[0].config.ServerAddr != "one.example" || targets[1].config.ServerAddr != "two.example" || targets[0].remotePort != 7001 || targets[1].remotePort != 7002 || targets[1].config.Token != "two-token" {
		t.Fatal("attachment tunnel routing does not match registrations")
	}
	if targets[0].config.AccessToken != "one-access" || targets[1].config.AccessToken != "two-access" {
		t.Fatal("attachment tunnel tokens do not match their attachments")
	}
}

func TestHostTunnelTargetsLegacyAccessToken(t *testing.T) {
	fc := &conf.FileConfig{AccessToken: "home-access"}
	targets := hostTunnelTargets(fc, &conf.Config{AgentName: "home"})
	if len(targets) != 1 || targets[0].config.AccessToken != "home-access" {
		t.Fatal("home tunnel did not carry its access token")
	}
}
