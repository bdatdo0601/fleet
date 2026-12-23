import { api } from './api';
import type { JsonObject, JsonValue } from './decode';

export interface ToolDef {
  id: string;
  pack: string;
  name: string;
  description?: string;
  effect: 'query' | 'mutation';
  destructive?: boolean;
  internet?: boolean;
  input_schema?: JsonObject;
}

export interface ToolPack {
  slug: string;
  title?: string;
  description?: string;
  runtime: string;
  plugin_name?: string;
  skill_name?: string;
  active_version?: string;
  sha256?: string;
  trust_status?: string;
  enabled: boolean;
  has_ui?: boolean;
  has_sqlite?: boolean;
  tool_count: number;
  read_only?: boolean;
  tools?: ToolDef[];
  exposure?: {
    profile?: string;
    tags?: { any?: string[]; all?: string[]; not?: string[] };
    repos?: string[];
  };
  approval?: {
    default?: string;
    require_approval_tools?: string[];
  };
}

export interface PolicyRule {
  id: string;
  description?: string;
  cedar: string;
  source?: string;
  enabled: boolean;
  created_by?: string;
  updated_at?: string;
}

export interface SessionGrant {
  id: string;
  description?: string;
  packs?: string[];
  effects?: string[];
  tools_allow?: string[];
  tools_deny?: string[];
  allow_code_exec: boolean;
  approval_mode?: string;
  revoked?: boolean;
}

export interface ToolProvider {
  id: string;
  name: string;
  auth_method: string;
  allowed_hosts: string[];
  placement: string;
  health_url?: string;
}

export interface ToolAccount {
  id: string;
  provider_id: string;
  label: string;
  op_ref?: string;
  status?: string;
  last_error?: string;
}

export interface JevConfig {
  enabled: boolean;
  model: string;
  guarded_tools: string[];
  safe_threshold: number;
  suspicious_threshold: number;
  timeout_ms: number;
}

export interface ToolApproval {
  id: string;
  principal_kind: string;
  principal_id: string;
  device?: string;
  session_id?: string;
  channel_id?: string;
  tool_id: string;
  pack?: string;
  args_json: string;
  summary: string;
  reason?: string;
  matched_rules?: string[];
  jev_label?: string;
  jev_prob?: number;
  web_only?: boolean;
  status: string;
  decision_note?: string;
  decided_by?: string;
  approval_url?: string;
  created_at: string;
}

export interface AuditEntry {
  id: number;
  principal_kind: string;
  principal_id: string;
  device?: string;
  grant?: string;
  tool_id: string;
  pack?: string;
  decision: string;
  jev_label?: string;
  jev_prob?: number;
  duration_ms: number;
  error?: string;
  created_at: string;
}

export interface SimulateResult {
  decision: 'allow' | 'ask' | 'deny';
  matched_policies?: string[];
  reason?: string;
  web_only?: boolean;
}

export interface CodeExecResult {
  exit_code: number;
  stdout?: string;
  stderr?: string;
  has_result?: boolean;
  result?: JsonValue;
  tools_used?: string[];
  calls: number;
  duration_ms: number;
}

export interface PackDetailResponse {
  content?: string;
  tools?: ToolDef[];
}

export interface PoliciesResponse {
  policies: PolicyRule[];
  floor: string;
}

export async function listAdminPacks() {
  const res = await api<{ packs?: ToolPack[] }>('GET', '/v1/tools/admin/packs');

  return res.packs ?? [];
}

export function readPackDetail(slug: string) {
  return api<PackDetailResponse>('GET', `/v1/tools/packs/${encodeURIComponent(slug)}`);
}

export function callTool(tool: string, args: JsonObject) {
  return api<JsonValue>('POST', '/v1/tools/call', { tool, arguments: args });
}

export function execCode(lang: 'python' | 'ts', code: string) {
  return api<CodeExecResult>('POST', '/v1/tools/exec', { lang, code });
}

export function listPolicies() {
  return api<PoliciesResponse>('GET', '/v1/tools/admin/policies');
}

export function savePolicy(rule: PolicyRule) {
  return api<PolicyRule>('PUT', '/v1/tools/admin/policies', rule);
}

export async function deletePolicy(id: string) {
  await api('DELETE', `/v1/tools/admin/policies/${encodeURIComponent(id)}`);
}

export function getJevConfig() {
  return api<JevConfig>('GET', '/v1/tools/admin/jev');
}

export function saveJevConfig(cfg: JevConfig) {
  return api<JevConfig>('PUT', '/v1/tools/admin/jev', cfg);
}

export function simulateAccess(payload: {
  principal: JsonObject;
  tool_id: string;
  args?: JsonObject;
  target_device?: JsonObject;
}) {
  return api<SimulateResult>('POST', '/v1/tools/admin/simulate', payload);
}

export async function listProviders() {
  const res = await api<{ providers?: ToolProvider[] }>('GET', '/v1/tools/admin/providers');

  return res.providers ?? [];
}

export async function listAccounts() {
  const res = await api<{ accounts?: ToolAccount[] }>('GET', '/v1/tools/admin/accounts');

  return res.accounts ?? [];
}

export function saveAccount(acc: ToolAccount) {
  return api<ToolAccount>('PUT', '/v1/tools/admin/accounts', acc);
}

export function checkAccountHealth(id: string) {
  return api<ToolAccount>('POST', `/v1/tools/admin/accounts/${encodeURIComponent(id)}/health`);
}

export async function listGrants() {
  const res = await api<{ grants?: SessionGrant[] }>('GET', '/v1/tools/admin/grants');

  return res.grants ?? [];
}

export function saveGrant(grant: SessionGrant) {
  return api<SessionGrant>('PUT', '/v1/tools/admin/grants', grant);
}

export async function deleteGrant(id: string) {
  await api('DELETE', `/v1/tools/admin/grants/${encodeURIComponent(id)}`);
}

export async function listApprovals(status = '') {
  const q = status ? `?status=${encodeURIComponent(status)}` : '';
  const res = await api<{ approvals?: ToolApproval[] }>('GET', `/v1/tools/approvals${q}`);

  return res.approvals ?? [];
}

export function decideApproval(id: string, status: 'approved' | 'denied', note = '') {
  return api<ToolApproval>('POST', `/v1/tools/approvals/${encodeURIComponent(id)}/decide`, {
    status,
    note,
  });
}

export async function listAudit(limit = 100) {
  const res = await api<{ audit?: AuditEntry[] }>('GET', `/v1/tools/audit?limit=${limit}`);

  return res.audit ?? [];
}

export function migrateLegacyTools() {
  return api('POST', '/v1/tools/admin/migrate');
}
