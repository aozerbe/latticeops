import { normalizeVPNStatus } from "./vpn-status.ts";
import assert from "node:assert/strict";
import test from "node:test";

test("normalizeVPNStatus maps live Go GET /api/vpn/status payload", () => {
  const got = normalizeVPNStatus({
    vpn_only_mode: true,
    vpn_interface: "auto",
    vpn_require_egress_gate: true,
    vpn_exempt_cidrs: ["127.0.0.0/8", "::1/128"],
    ready: true,
    tunnel_up: true,
    active_interface: "wg0-mullvad",
    addresses: ["10.64.0.1/32"],
    available_tunnels: [
      { name: "wg0-mullvad", up: true, addresses: ["10.64.0.1/32"] },
      { name: "tun0", up: false },
    ],
    egress_gate: {
      enforce_marker: true,
      systemd_state: "active",
      nft_table: "present",
      active: true,
    },
    global_proxy_configured: true,
    global_proxy: "socks5://127.0.0.1:1080",
  });

  assert.equal(got.enabled, true);
  assert.equal(got.ready, true);
  assert.equal(got.interface, "wg0-mullvad");
  assert.equal(got.requested_interface, "auto");
  assert.deepEqual(got.addresses, ["10.64.0.1/32"]);
  assert.equal(got.egress_gate_required, true);
  assert.equal(got.egress_gate_active, true);
  assert.equal(got.egress_gate_status, "active");
  assert.equal(got.global_proxy, "socks5://127.0.0.1:1080");
  assert.deepEqual(got.exempt_cidrs, ["127.0.0.0/8", "::1/128"]);
  assert.deepEqual(got.interfaces, [
    { name: "wg0-mullvad", up: true, addresses: ["10.64.0.1/32"] },
    { name: "tun0", up: false, addresses: [] },
  ]);
  assert.equal(got.error, undefined);
});

test("normalizeVPNStatus unwraps Go POST /api/vpn/verify VPNVerifyResult and preserves message/error", () => {
  const okRes = normalizeVPNStatus({
    ok: true,
    ready: true,
    probe_ran: false,
    message: "VPN tunnel 'wg0-mullvad' is up (10.64.0.1/32)",
    status: {
      vpn_only_mode: true,
      vpn_interface: "wg0-mullvad",
      vpn_require_egress_gate: false,
      vpn_exempt_cidrs: ["127.0.0.0/8"],
      ready: true,
      tunnel_up: true,
      active_interface: "wg0-mullvad",
      addresses: ["10.64.0.1/32"],
      available_tunnels: [{ name: "wg0-mullvad", up: true, addresses: ["10.64.0.1/32"] }],
      egress_gate: {
        enforce_marker: false,
        systemd_state: "inactive",
        nft_table: "missing",
        active: false,
      },
    },
  });

  assert.equal(okRes.enabled, true);
  assert.equal(okRes.ready, true);
  assert.equal(okRes.interface, "wg0-mullvad");
  assert.equal(okRes.requested_interface, "wg0-mullvad");
  assert.equal(okRes.egress_gate_required, false);
  assert.equal(okRes.egress_gate_active, false);
  assert.equal(okRes.egress_gate_status, "inactive");
  assert.equal(okRes.message, "VPN tunnel 'wg0-mullvad' is up (10.64.0.1/32)");
  assert.equal(okRes.error, undefined);

  const failedProbeRes = normalizeVPNStatus({
    ok: false,
    ready: true,
    probe_ran: true,
    probe_success: false,
    probe_error: "dial tcp: timeout",
    message: "VPN tunnel 'wg0-mullvad' is up, but external probe failed: dial tcp: timeout",
    error: "VPN tunnel 'wg0-mullvad' is up, but external probe failed: dial tcp: timeout",
    status: {
      vpn_only_mode: true,
      vpn_interface: "auto",
      vpn_require_egress_gate: true,
      vpn_exempt_cidrs: ["127.0.0.0/8", "::1/128"],
      ready: true,
      tunnel_up: true,
      active_interface: "wg0-mullvad",
      addresses: ["10.64.0.1/32"],
      available_tunnels: [],
      egress_gate: {
        enforce_marker: true,
        systemd_state: "active",
        nft_table: "present",
        active: true,
      },
    },
  });

  assert.equal(failedProbeRes.enabled, true);
  assert.equal(failedProbeRes.ready, false);
  assert.equal(failedProbeRes.error, "VPN tunnel 'wg0-mullvad' is up, but external probe failed: dial tcp: timeout");
  assert.equal(failedProbeRes.message, "VPN tunnel 'wg0-mullvad' is up, but external probe failed: dial tcp: timeout");
});

test("normalizeVPNStatus preserves flat mock handler responses identically", () => {
  const mock = normalizeVPNStatus({
    enabled: false,
    ready: false,
    interface: "",
    requested_interface: "auto",
    addresses: [],
    egress_gate_required: false,
    egress_gate_active: false,
    exempt_cidrs: ["127.0.0.0/8", "::1/128"],
    message: "VPN-only work mode is disabled",
    checked_at: "2026-12-25T18:00:00.000Z",
    interfaces: [],
  });

  assert.deepEqual(mock, {
    enabled: false,
    ready: false,
    interface: "",
    requested_interface: "auto",
    addresses: [],
    egress_gate_required: false,
    egress_gate_active: false,
    exempt_cidrs: ["127.0.0.0/8", "::1/128"],
    message: "VPN-only work mode is disabled",
    checked_at: "2026-12-25T18:00:00.000Z",
    interfaces: [],
  });
});
