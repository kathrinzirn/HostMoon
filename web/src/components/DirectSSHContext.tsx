import { createContext, useContext, type MutableRefObject } from 'react';
import type {
  DirectSSHGrantResponse,
  DirectSSHLaunchAction,
  DirectSSHPreferredFamily,
  DirectSSHTemplateId,
} from '../utils/directSsh';

export interface DirectSSHTriggerOptions {
  onStarted?: () => void;
  preferredFamily?: DirectSSHPreferredFamily | null;
  preferredIP?: string | null;
}

export interface DirectSSHPreflight {
  launchAction: 'native' | 'copy';
  templateId: DirectSSHTemplateId;
  grantPromise: Promise<DirectSSHGrantResponse>;
  syncClipboardPromise: Promise<boolean> | null;
}

export interface DirectSSHTriggerRequest {
  seq: number;
  host: any;
  opts?: DirectSSHTriggerOptions;
  preflight?: DirectSSHPreflight;
}

export interface DirectSSHContextValue {
  activeHostId: string | null;
  willLaunchNativeTerminal: boolean;
  launchAction: DirectSSHLaunchAction;
  triggerCopySSH: (host: any, opts?: DirectSSHTriggerOptions) => void;
}

export interface DirectSSHRuntimeProps {
  // hm:if webssh
  webSSHEnabled: boolean;
  onWebSSHEnabledChange: (enabled: boolean) => void;
  // hm:end
  launchAction: DirectSSHLaunchAction;
  willLaunchNativeTerminal: boolean;
  pendingRequests: DirectSSHTriggerRequest[];
  onConsumeRequests: (upToSeq: number) => void;
  onActiveHostIdChange: (hostId: string | null) => void;
  dispatchRef: MutableRefObject<((req: DirectSSHTriggerRequest) => void) | null>;
}

export const DirectSSHContext = createContext<DirectSSHContextValue | null>(null);

export function useDirectSSHContext(): DirectSSHContextValue | null {
  return useContext(DirectSSHContext);
}
