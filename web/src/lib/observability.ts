export interface ObservabilityStatus {
  installed: boolean;
  running: boolean;
  url?: string;
  domain?: string;
  vm_ok: boolean;
  vl_ok: boolean;
  vmui_url?: string;
  vlui_url?: string;
  vmui_external_url?: string;
  vlui_external_url?: string;
  tailed_logs?: string[];
  scraped_plugins?: string[];
  spool_path?: string;
  spool_bytes: number;
  spool_files: number;
  hose_ok?: boolean;
  hose_last_status?: number;
  hose_last_error?: string;
  hose_last_push_at?: string;
  hose_consecutive_failures?: number;
  hose_replaying?: boolean;
  hose_replayed_records?: number;
  error?: string;
}
