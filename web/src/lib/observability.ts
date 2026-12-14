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
  error?: string;
}
