export interface ObservabilityDashboardLink {
  slug: string;
  title: string;
  path: string;
  url?: string;
}

export interface ObservabilityStatus {
  installed: boolean;
  running: boolean;
  url?: string;
  domain?: string;
  vm_ok: boolean;
  vl_ok: boolean;
  perses_running: boolean;
  idle_timeout?: string;
  last_activity?: string;
  dashboards?: ObservabilityDashboardLink[];
  plugin_dashboards?: string[];
  tailed_logs?: string[];
  scraped_plugins?: string[];
  spool_path?: string;
  spool_bytes: number;
  spool_files: number;
  error?: string;
}

export interface PersesStopResponse {
  ok: boolean;
  stopped: boolean;
}
