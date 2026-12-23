import { isJsonObject, isNumber, isString, type JsonObject } from './decode';

export interface VncEndpointInfo {
  vnc_url: string;
  vnc_addr: string;
  vnc_port: number;
}

export function parseVncEndpoints(raw: JsonObject | undefined) {
  const map = new Map<string, VncEndpointInfo>();

  if (!raw) {
    return map;
  }

  for (const [leaseId, entry] of Object.entries(raw)) {
    if (!isJsonObject(entry)) {
      continue;
    }

    const vncUrl = isString(entry.vnc_url) ? entry.vnc_url : '';
    const vncAddr = isString(entry.vnc_addr) ? entry.vnc_addr : '';
    const vncPort = isNumber(entry.vnc_port) ? entry.vnc_port : 0;

    if (vncUrl && vncAddr && vncPort > 0) {
      map.set(leaseId, { vnc_url: vncUrl, vnc_addr: vncAddr, vnc_port: vncPort });
    }
  }

  return map;
}

export type VncCredentialType = 'username' | 'password' | 'target';

export interface VncCredentials {
  username?: string;
  password?: string;
  target?: string;
}

export interface VncEventMap {
  connect: CustomEvent<Record<string, never>>;
  disconnect: CustomEvent<{ clean: boolean }>;
  credentialsrequired: CustomEvent<{ types: VncCredentialType[] }>;
  securityfailure: CustomEvent<{ status: number; reason?: string }>;
  clipboard: CustomEvent<{ text: string }>;
  desktopname: CustomEvent<{ name: string }>;
}

export interface VncRfbClient {
  scaleViewport: boolean;
  clipViewport: boolean;
  dragViewport: boolean;
  resizeSession: boolean;
  showDotCursor: boolean;
  viewOnly: boolean;
  addEventListener<K extends keyof VncEventMap>(
    type: K,
    listener: (ev: VncEventMap[K]) => void
  ): void;
  sendCredentials(creds: VncCredentials): void;
  sendKey(keysym: number, code: string | null, down?: boolean): void;
  sendCtrlAltDel(): void;
  clipboardPasteFrom(text: string): void;
  focus(options?: FocusOptions): void;
  blur(): void;
  disconnect(): void;
}

export interface VncKeySpec {
  keysym: number;
  code: string;
}

export const VNC_KEYS = {
  ctrl: { keysym: 0xff_e3, code: 'ControlLeft' },
  alt: { keysym: 0xff_e9, code: 'AltLeft' },
  cmd: { keysym: 0xff_eb, code: 'MetaLeft' },
  shift: { keysym: 0xff_e1, code: 'ShiftLeft' },
  escape: { keysym: 0xff_1b, code: 'Escape' },
  tab: { keysym: 0xff_09, code: 'Tab' },
  enter: { keysym: 0xff_0d, code: 'Enter' },
  backspace: { keysym: 0xff_08, code: 'Backspace' },
  delete: { keysym: 0xff_ff, code: 'Delete' },
  space: { keysym: 0x00_20, code: 'Space' },
  left: { keysym: 0xff_51, code: 'ArrowLeft' },
  up: { keysym: 0xff_52, code: 'ArrowUp' },
  down: { keysym: 0xff_54, code: 'ArrowDown' },
  right: { keysym: 0xff_53, code: 'ArrowRight' },
} as const satisfies Record<string, VncKeySpec>;

export function charToVncKeysym(ch: string) {
  if (ch === '\n' || ch === '\r') {
    return { keysym: VNC_KEYS.enter.keysym, code: VNC_KEYS.enter.code };
  }

  if (ch === '\t') {
    return { keysym: VNC_KEYS.tab.keysym, code: VNC_KEYS.tab.code };
  }

  const cp = ch.codePointAt(0);

  if (cp === undefined) {
    return null;
  }

  if ((cp >= 0x20 && cp <= 0x7e) || (cp >= 0xa0 && cp <= 0xff)) {
    return { keysym: cp, code: null };
  }

  if (cp >= 0x1_00) {
    return { keysym: 0x01_00_00_00 | cp, code: null };
  }

  return null;
}

export function sendTextToVnc(client: VncRfbClient, text: string) {
  for (const ch of text) {
    const mapped = charToVncKeysym(ch);

    if (mapped) {
      client.sendKey(mapped.keysym, mapped.code);
    }
  }
}

export type VncRfbFactory = (
  target: HTMLElement,
  url: string
) => VncRfbClient | Promise<VncRfbClient>;

let customFactory: VncRfbFactory | null = null;

export function setVncRfbFactoryForTest(fn: VncRfbFactory | null) {
  customFactory = fn;
}

export async function createVncRfbClient(target: HTMLElement, url: string) {
  if (customFactory) {
    return customFactory(target, url);
  }

  const { default: RFB } = await import('@novnc/novnc');
  const client: VncRfbClient = new RFB(target, url);

  return client;
}
