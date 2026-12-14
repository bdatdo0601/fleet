import type { MachineWindow } from './machineTelemetry';
import type { LogsWindow, TelemetryLaneFilter, TelemetryTab, TelemetryWindow } from './telemetry';

export const TELEMETRY_TAB_SPECS: readonly { id: TelemetryTab; label: string }[] = [
  { id: 'inference', label: 'Inference' },
  { id: 'calls', label: 'Call Log' },
  { id: 'machines', label: 'Machines' },
  { id: 'ops', label: 'Ops & Health' },
  { id: 'traffic', label: 'Traffic' },
  { id: 'logs', label: 'Logs' },
  { id: 'explorer', label: 'Explorer' },
];

export function parseTelemetryTabRoute(raw: string) {
  const head = raw.trim().toLowerCase().split('/')[0] || '';

  for (const spec of TELEMETRY_TAB_SPECS) {
    if (spec.id === head) {
      return spec.id;
    }
  }

  return null;
}

export interface TelemetryPathParams {
  infWindow: TelemetryWindow;
  infLane: TelemetryLaneFilter;
  infModule: string;
  infStream: string;
  infModel: string;
  machineWindow: MachineWindow;
  machineDevice: string;
  opsWindow: TelemetryWindow;
  trafficWindow: TelemetryWindow;
  trafficService: string;
  trafficSubdomain: string;
  logsWindow: LogsWindow;
  logsLevel: string;
  logsSource: string;
  logsService: string;
  logsPlugin: string;
  logsQuery: string;
}

function appendIfPresent(qs: URLSearchParams, key: string, val: string) {
  if (val) {
    qs.set(key, val);
  }
}

export function buildInferencePath(p: TelemetryPathParams) {
  const qs = new URLSearchParams();

  qs.set('window', p.infWindow);
  appendIfPresent(qs, 'lane', p.infLane);
  appendIfPresent(qs, 'module', p.infModule);
  appendIfPresent(qs, 'stream', p.infStream);
  appendIfPresent(qs, 'model', p.infModel);

  return `/v1/telemetry/inference?${qs.toString()}`;
}

export function buildMachinePath(p: TelemetryPathParams) {
  const qs = new URLSearchParams();

  qs.set('window', p.machineWindow);

  if (p.machineDevice && p.machineDevice !== 'all') {
    qs.set('device', p.machineDevice);
  }

  return `/v1/telemetry/machines?${qs.toString()}`;
}

export function buildTrafficPath(p: TelemetryPathParams) {
  const qs = new URLSearchParams();

  qs.set('window', p.trafficWindow);
  appendIfPresent(qs, 'service', p.trafficService);
  appendIfPresent(qs, 'subdomain', p.trafficSubdomain);

  return `/v1/telemetry/traffic?${qs.toString()}`;
}

export function buildLogsPath(p: TelemetryPathParams) {
  const qs = new URLSearchParams();

  qs.set('window', p.logsWindow);
  appendIfPresent(qs, 'level', p.logsLevel);
  appendIfPresent(qs, 'source', p.logsSource);
  appendIfPresent(qs, 'service', p.logsService);
  appendIfPresent(qs, 'plugin', p.logsPlugin);
  appendIfPresent(qs, 'q', p.logsQuery);

  return `/v1/telemetry/logs?${qs.toString()}`;
}

export function buildTelemetryTabPath(tab: TelemetryTab, p: TelemetryPathParams) {
  switch (tab) {
    case 'inference':
    case 'calls':
      return buildInferencePath(p);
    case 'machines':
      return buildMachinePath(p);
    case 'ops':
      return `/v1/telemetry/ops?window=${encodeURIComponent(p.opsWindow)}`;
    case 'traffic':
      return buildTrafficPath(p);
    case 'logs':
      return buildLogsPath(p);
    case 'explorer':
      return '';
  }
}
