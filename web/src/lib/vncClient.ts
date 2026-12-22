import RFB from '@novnc/novnc';

export interface VncRfbClient {
  scaleViewport: boolean;
  resizeSession: boolean;
  addEventListener(type: string, listener: (ev: Event) => void): void;
  sendCredentials(creds: { password?: string }): void;
  disconnect(): void;
}

export type VncRfbFactory = (target: HTMLElement, url: string) => VncRfbClient;

let customFactory: VncRfbFactory | null = null;

export function setVncRfbFactoryForTest(fn: VncRfbFactory | null) {
  customFactory = fn;
}

export function createVncRfbClient(target: HTMLElement, url: string) {
  if (customFactory) {
    return customFactory(target, url);
  }

  return new RFB(target, url);
}
