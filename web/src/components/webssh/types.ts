import type { DirectSSHAddressCandidate, DirectSSHPreferredFamily } from '../../utils/directSsh';

export interface WebSSHSessionInfo {
  session_id: string;
  grant_id: string;
  host_id: string;
  host_name: string;
  target_user: string;
  connected_addr: string;
  candidates?: DirectSSHAddressCandidate[];
  host_key_fp: string;
  mode: string;
  term: string;
  cols: number;
  rows: number;
  sftp_connected: boolean;
  sftp_home_dir?: string;
  attached: boolean;
  via: string;
  created_at: string;
  last_active_at: string;
  start_seq: number;
  end_seq: number;
  idle_ttl_sec: number;
  closed: boolean;
  exit_code?: number;
  close_error?: string;
  transport_mode?: 'webrtc' | 'relay';
  webrtc_supported?: boolean;
  stun_servers?: string[];
}

export type WebSSHConnStatus = 'connecting' | 'connected' | 'reconnecting' | 'closed' | 'error';

export interface WebSSHOpenTarget {
  hostId: string;
  hostName: string;
  requirePasskey?: boolean;
  preferredFamily?: DirectSSHPreferredFamily | null;
  preferredIP?: string | null;
  targetUser?: string;
  stepupToken?: string;
  reuseGrantId?: string;
  reuseGrantToken?: string;
  fallbackNotice?: string;
  preferredTransport?: 'auto' | 'webrtc' | 'relay';
}

export interface WebSSHTabRecord {
  tabId: string;
  hostId: string;
  hostName: string;
  requirePasskey: boolean;
  preferredFamily?: DirectSSHPreferredFamily | null;
  preferredIP?: string | null;
  targetUser?: string;
  session: WebSSHSessionInfo | null;
  status: WebSSHConnStatus;
  error?: string;
  exitCode?: number | null;
  closeReason?: string;
  rttMs?: number | null;
  transportKind?: 'webrtc' | 'relay';
  candidateKind?: 'lan' | 'p2p' | 'unknown';
  remotePeerAddr?: string;
  remotePeerProtocol?: string;
  wsRttMs?: number | null;
  upstreamRttMs?: number | null;
  transportNote?: string;
  /** 仅用于该标签曾激活过 SFTP 后再延迟挂载伴随连接，避免无谓建第二条 SSH 链路 */
  sftpActivated: boolean;
}

export interface WebSSHSFTPEntry {
  name: string;
  path: string;
  is_dir: boolean;
  is_symlink: boolean;
  link_target?: string;
  size: number;
  mode: string;
  mode_octal: string;
  mod_time: string;
  uid?: number;
  gid?: number;
}

export interface WebSSHSFTPListResponse {
  cwd: string;
  home_dir: string;
  parent?: string;
  truncated?: boolean;
  entries: WebSSHSFTPEntry[];
}

export interface WebSSHSFTPReadResponse {
  path: string;
  name: string;
  size: number;
  offset: number;
  bytes_read: number;
  eof: boolean;
  truncated: boolean;
  is_binary: boolean;
  encoding: string;
  content?: string;
  content_base64?: string;
  mode_octal: string;
  mod_time: string;
  sha256?: string;
}

export interface WebSSHSFTPWritePayload {
  path: string;
  content?: string;
  content_base64?: string;
  offset?: number;
  truncate?: boolean;
  mode?: string;
  create_parents?: boolean;
}

export interface WebSSHSFTPWriteResponse {
  path: string;
  written: number;
  offset: number;
  size: number;
  mode_octal: string;
  sha256: string;
}

export interface SFTPUploadTask {
  id: string;
  fileName: string;
  remotePath: string;
  totalBytes: number;
  uploadedBytes: number;
  status: 'uploading' | 'done' | 'error' | 'canceled';
  error?: string;
}
