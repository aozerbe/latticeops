import type { VPNInterfaceInfo, VPNStatus } from "./types.ts";

type RawRecord = Record<string, unknown>;

function asRecord(value: unknown): RawRecord | null {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as RawRecord) : null;
}

function asString(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

function asNonEmptyString(value: unknown): string | undefined {
  return typeof value === "string" && value.length > 0 ? value : undefined;
}

function asBoolean(value: unknown): boolean | undefined {
  return typeof value === "boolean" ? value : undefined;
}

function asStringArray(value: unknown): string[] | undefined {
  if (!Array.isArray(value)) return undefined;
  return value.filter((item): item is string => typeof item === "string");
}

function normalizeInterfaces(value: unknown): VPNInterfaceInfo[] | undefined {
  if (!Array.isArray(value)) return undefined;
  const out: VPNInterfaceInfo[] = [];
  for (const item of value) {
    const rec = asRecord(item);
    if (!rec) continue;
    out.push({
      name: typeof rec.name === "string" ? rec.name : "",
      up: Boolean(rec.up),
      addresses: asStringArray(rec.addresses) ?? [],
    });
  }
  return out;
}

export function normalizeVPNStatus(raw: unknown): VPNStatus {
  const outer = asRecord(raw) ?? {};
  const nested = asRecord(outer.status);
  const base = nested ?? outer;
  const egressGate = asRecord(base.egress_gate);

  const enabled = Boolean(base.enabled ?? base.vpn_only_mode ?? outer.enabled ?? outer.vpn_only_mode);
  const ready =
    nested && typeof outer.ok === "boolean"
      ? Boolean(outer.ok && (base.ready ?? outer.ready))
      : Boolean(base.ready ?? outer.ready);

  const iface = asString(base.interface ?? base.active_interface);
  const requestedIface = asString(base.requested_interface ?? base.vpn_interface);
  const addresses = asStringArray(base.addresses);
  const egressGateRequired = asBoolean(base.egress_gate_required) ?? asBoolean(base.vpn_require_egress_gate);
  const egressGateActive = asBoolean(base.egress_gate_active) ?? asBoolean(egressGate?.active);
  const egressGateStatus =
    asNonEmptyString(base.egress_gate_status) ??
    asNonEmptyString(egressGate?.systemd_state) ??
    asNonEmptyString(egressGate?.nft_table);
  const globalProxy = asString(base.global_proxy);
  const exemptCidrs = asStringArray(base.exempt_cidrs ?? base.vpn_exempt_cidrs);
  const message = asNonEmptyString(outer.message) ?? asNonEmptyString(base.message);
  const error = asNonEmptyString(outer.error) ?? asNonEmptyString(base.error) ?? asNonEmptyString(outer.probe_error);
  const checkedAt = asNonEmptyString(base.checked_at) ?? asNonEmptyString(outer.checked_at);
  const interfaces = normalizeInterfaces(base.interfaces ?? base.available_tunnels);

  return {
    enabled,
    ready,
    ...(iface !== undefined ? { interface: iface } : {}),
    ...(requestedIface !== undefined ? { requested_interface: requestedIface } : {}),
    ...(addresses !== undefined ? { addresses } : {}),
    ...(egressGateRequired !== undefined ? { egress_gate_required: egressGateRequired } : {}),
    ...(egressGateActive !== undefined ? { egress_gate_active: egressGateActive } : {}),
    ...(egressGateStatus !== undefined ? { egress_gate_status: egressGateStatus } : {}),
    ...(globalProxy !== undefined ? { global_proxy: globalProxy } : {}),
    ...(exemptCidrs !== undefined ? { exempt_cidrs: exemptCidrs } : {}),
    ...(message !== undefined ? { message } : {}),
    ...(error !== undefined ? { error } : {}),
    ...(checkedAt !== undefined ? { checked_at: checkedAt } : {}),
    ...(interfaces !== undefined ? { interfaces } : {}),
  };
}
