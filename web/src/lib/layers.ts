import type { OverviewData } from './types';

export interface OverviewLayersSummary {
  core: {
    ready: boolean;
    tls: boolean;
    auth: boolean;
    auth_plugin_installed: boolean;
    observability: boolean;
    toolplane: boolean;
    events: boolean;
    memory: boolean;
  };
  assistant: {
    installed: boolean;
    running: boolean;
    enabled: boolean;
    configured: boolean;
  };
  plugins: {
    installed: number;
    names: string[];
  };
}

export function isAssistantAvailable(ov: OverviewData | null | undefined) {
  if (!ov) {
    return false;
  }

  if (ov.layers?.assistant) {
    return ov.layers.assistant.running || ov.layers.assistant.enabled;
  }

  return Boolean(ov.assistant?.enabled);
}

export function isAssistantInstalled(ov: OverviewData | null | undefined) {
  if (!ov) {
    return false;
  }

  if (ov.layers?.assistant) {
    return (
      ov.layers.assistant.installed || ov.layers.assistant.running || ov.layers.assistant.enabled
    );
  }

  return Boolean(ov.assistant?.enabled);
}
