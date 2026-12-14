// HostMoon 浏览器 WebRTC DataChannel 直连终端 ("pty") 与伴随 SFTP ("sftp") 传输层

import { apiFetch } from '../api';
import type {
  WebSSHSFTPEntry,
  WebSSHSFTPListResponse,
  WebSSHSFTPReadResponse,
  WebSSHSFTPWritePayload,
  WebSSHSFTPWriteResponse,
} from '../components/webssh/types';
import {
  WS_FRAME_CONTROL,
  WS_FRAME_DATA,
  decodeWSFrame,
  encodeWSPingFrame,
} from './webSsh';

export type WebSSHTransportKind = 'webrtc' | 'relay';
export type WebSSHCandidateKind = 'lan' | 'p2p' | 'unknown';

export interface WebSSHRTCStatsInfo {
  transport: WebSSHTransportKind;
  candidateKind: WebSSHCandidateKind;
  remoteAddr?: string;
  protocol?: string;
  rttMs?: number | null;
  wsRttMs?: number | null;
  upstreamRttMs?: number | null;
}

export interface WebSSHRTCConnectOptions {
  sessionId: string;
  stunServers?: string[];
  cols: number;
  rows: number;
  term?: string;
  timeoutMs?: number;
  onData: (data: Uint8Array, endSeq: string) => void;
  onReady?: (payload: Record<string, any>) => void;
  onPong?: (rttMs: number, payload: Record<string, any>) => void;
  onExit?: (exitCode: number | null, reason: string) => void;
  onError?: (message: string) => void;
  onStats?: (stats: WebSSHRTCStatsInfo) => void;
  onDisconnected?: (reason: string) => void;
}

export interface WebSSHRTCConnectResult {
  sessionId: string;
  connectionId: string;
  hostKeyFP: string;
  candidateCount: number;
}

export interface WebSSHSFTPUploadOptions {
  mkdir?: boolean;
  mode?: string;
  onProgress?: (uploaded: number, total: number) => void;
  signal?: AbortSignal;
}

export interface WebSSHSFTPDownloadResult {
  blob: Blob;
  name: string;
  size: number;
  sha256?: string;
}

interface WebRTCOfferResponse {
  session_id: string;
  connection_id: string;
  answer_sdp: string;
  host_key_fp: string;
  candidate_count: number;
}

interface SFTPRPCEnvelope {
  ok: boolean;
  data?: any;
  error?: string;
}

interface PendingSFTPRequest {
  onJSON: (env: SFTPRPCEnvelope) => void;
  onChunk?: (chunk: Uint8Array) => void;
  onFail: (err: Error) => void;
  jsonParts?: Uint8Array[];
  jsonPartsBytes?: number;
  timer: number | null;
  timeoutMs: number;
}

export const RTC_MAX_CHUNK_BYTES = 32000;
const RTC_BUFFERED_LOW_THRESHOLD = 524288; // 512 KiB
const RTC_BUFFERED_HIGH_WATER = 1048576; // 1 MiB
const RTC_BUFFERED_POLL_MS = 50;
const RTC_ICE_GATHER_GRACE_MS = 250;
const RTC_ICE_GATHER_MAX_MS = 1200;
const RTC_DEFAULT_CONNECT_TIMEOUT_MS = 3800;
const RTC_PING_INTERVAL_MS = 5000;
const RTC_DISCONNECT_GRACE_MS = 4000;
const RTC_SFTP_OPEN_TIMEOUT_MS = 5000;
const RTC_SFTP_RPC_TIMEOUT_MS = 30000;
const RTC_SFTP_STREAM_IDLE_TIMEOUT_MS = 60000;
const RTC_PROGRESS_THROTTLE_MS = 60;

const SFTP_FRAME_HEADER_BYTES = 5;
const SFTP_FRAME_REQ_JSON = 0x10;
const SFTP_FRAME_REQ_CHUNK = 0x11;
const SFTP_FRAME_RESP_JSON = 0x20;
const SFTP_FRAME_RESP_CHUNK = 0x21;
const SFTP_FRAME_RESP_JSON_PART = 0x22;
const SFTP_MAX_RESP_JSON_BYTES = 16 * 1024 * 1024;

const textEncoder = new TextEncoder();
const textDecoder = new TextDecoder();

export function isWebRTCDataChannelSupported(): boolean {
  return (
    typeof RTCPeerConnection === 'function' &&
    typeof RTCPeerConnection.prototype?.createDataChannel === 'function'
  );
}

function createAbortError(message = '已取消'): Error {
  const err = new Error(message);
  err.name = 'AbortError';
  return err;
}

function isPrivateIPv4(ip: string): boolean {
  const parts = ip.split('.');
  if (parts.length !== 4) return false;
  const nums = parts.map((p) => (/^\d+$/.test(p) ? Number(p) : -1));
  if (nums.some((n) => n < 0 || n > 255)) return false;
  const [a, b] = nums;
  if (a === 10 || a === 127) return true;
  if (a === 172 && b >= 16 && b <= 31) return true;
  if (a === 192 && b === 168) return true;
  if (a === 169 && b === 254) return true;
  return false;
}

export function classifyCandidateKind(rawAddress?: string): WebSSHCandidateKind {
  if (!rawAddress) return 'unknown';
  let addr = rawAddress.trim().toLowerCase();
  if (!addr) return 'unknown';
  if (addr.startsWith('[') && addr.endsWith(']')) {
    addr = addr.slice(1, -1);
  }
  const zoneIdx = addr.indexOf('%');
  if (zoneIdx >= 0) {
    addr = addr.slice(0, zoneIdx);
  }
  if (!addr) return 'unknown';
  if (addr.endsWith('.local')) return 'lan';
  if (addr.startsWith('::ffff:')) {
    const mapped = addr.slice(7);
    if (mapped.includes('.')) {
      return isPrivateIPv4(mapped) ? 'lan' : 'p2p';
    }
  }
  if (addr.includes('.')) {
    return isPrivateIPv4(addr) ? 'lan' : 'p2p';
  }
  if (addr.includes(':')) {
    if (addr === '::1') return 'lan';
    // fc00::/7 (ULA)
    if (/^f[cd][0-9a-f]{2}:/.test(addr)) return 'lan';
    // fe80::/10 (Link-Local)
    if (/^fe[89ab][0-9a-f]:/.test(addr)) return 'lan';
    return 'p2p';
  }
  return 'unknown';
}

function hasUsefulICECandidate(candidateLine: string): boolean {
  const tokens = candidateLine.trim().split(/\s+/);
  const typIdx = tokens.indexOf('typ');
  const candType = typIdx >= 0 ? tokens[typIdx + 1]?.toLowerCase() : '';
  if (candType === 'srflx' || candType === 'prflx') {
    return true;
  }
  if (candType === 'host' && tokens.length > 4) {
    const ip = tokens[4].toLowerCase();
    if (!ip || ip.endsWith('.local')) return false;
    if (ip === '0.0.0.0' || ip === '::' || ip === '::1' || ip.startsWith('127.')) return false;
    return true;
  }
  return false;
}

function formatEndpoint(addr?: string, port?: number): string | undefined {
  const clean = addr?.trim();
  if (!clean) return undefined;
  if (typeof port === 'number' && Number.isFinite(port) && port > 0) {
    return clean.includes(':') && !clean.startsWith('[') ? `[${clean}]:${port}` : `${clean}:${port}`;
  }
  return clean;
}

function encodeSFTPFrame(kind: number, reqId: number, payload?: Uint8Array): Uint8Array<ArrayBuffer> {
  const bodyLen = payload ? payload.byteLength : 0;
  const out = new Uint8Array(new ArrayBuffer(SFTP_FRAME_HEADER_BYTES + bodyLen));
  out[0] = kind;
  const dv = new DataView(out.buffer);
  dv.setUint32(1, reqId >>> 0, false);
  if (payload && bodyLen > 0) {
    out.set(payload, SFTP_FRAME_HEADER_BYTES);
  }
  return out;
}

function sendDCBytes(dc: RTCDataChannel, bytes: Uint8Array): void {
  if (bytes.buffer instanceof ArrayBuffer) {
    dc.send(new Uint8Array(bytes.buffer, bytes.byteOffset, bytes.byteLength));
    return;
  }
  const copy = new Uint8Array(new ArrayBuffer(bytes.byteLength));
  copy.set(bytes);
  dc.send(copy);
}

function waitForICEGathering(
  pc: RTCPeerConnection,
  graceMs: number,
  maxMs: number,
  abortSignal: AbortSignal
): Promise<void> {
  if (pc.iceGatheringState === 'complete' || abortSignal.aborted) {
    return Promise.resolve();
  }
  return new Promise<void>((resolve) => {
    let settled = false;
    let graceTimer: number | null = null;
    let maxTimer: number | null = null;

    const finish = () => {
      if (settled) return;
      settled = true;
      if (graceTimer !== null) window.clearTimeout(graceTimer);
      if (maxTimer !== null) window.clearTimeout(maxTimer);
      pc.removeEventListener('icegatheringstatechange', onStateChange);
      pc.removeEventListener('icecandidate', onCandidate);
      abortSignal.removeEventListener('abort', finish);
      resolve();
    };

    const onStateChange = () => {
      if (pc.iceGatheringState === 'complete') {
        finish();
      }
    };

    const onCandidate = (ev: RTCPeerConnectionIceEvent) => {
      if (!ev.candidate) {
        finish();
        return;
      }
      if (graceTimer === null && hasUsefulICECandidate(ev.candidate.candidate || '')) {
        graceTimer = window.setTimeout(finish, graceMs);
      }
    };

    pc.addEventListener('icegatheringstatechange', onStateChange);
    pc.addEventListener('icecandidate', onCandidate);
    abortSignal.addEventListener('abort', finish, { once: true });
    maxTimer = window.setTimeout(finish, maxMs);
  });
}

function waitForBufferedLow(dc: RTCDataChannel, signal?: AbortSignal): Promise<void> {
  if (signal?.aborted) {
    return Promise.reject(createAbortError());
  }
  if (dc.readyState !== 'open') {
    return Promise.reject(new Error('WebRTC SFTP 通道已关闭'));
  }
  if (dc.bufferedAmount < RTC_BUFFERED_HIGH_WATER) {
    return Promise.resolve();
  }
  return new Promise<void>((resolve, reject) => {
    let settled = false;
    let pollTimer: number | null = null;

    const cleanup = () => {
      if (pollTimer !== null) {
        window.clearInterval(pollTimer);
        pollTimer = null;
      }
      dc.removeEventListener('bufferedamountlow', check);
      dc.removeEventListener('close', onClose);
      dc.removeEventListener('error', onClose);
      signal?.removeEventListener('abort', onAbort);
    };

    const done = (err?: Error) => {
      if (settled) return;
      settled = true;
      cleanup();
      if (err) reject(err);
      else resolve();
    };

    const check = () => {
      if (signal?.aborted) {
        done(createAbortError());
        return;
      }
      if (dc.readyState !== 'open') {
        done(new Error('WebRTC SFTP 通道已关闭'));
        return;
      }
      if (dc.bufferedAmount <= RTC_BUFFERED_LOW_THRESHOLD) {
        done();
      }
    };

    const onClose = () => done(new Error('WebRTC SFTP 通道已断开'));
    const onAbort = () => done(createAbortError());

    dc.bufferedAmountLowThreshold = RTC_BUFFERED_LOW_THRESHOLD;
    dc.addEventListener('bufferedamountlow', check);
    dc.addEventListener('close', onClose, { once: true });
    dc.addEventListener('error', onClose, { once: true });
    signal?.addEventListener('abort', onAbort, { once: true });
    pollTimer = window.setInterval(check, RTC_BUFFERED_POLL_MS);
    check();
  });
}

function toUint8View(data: unknown): Uint8Array | null {
  if (data instanceof ArrayBuffer) {
    return new Uint8Array(data);
  }
  if (ArrayBuffer.isView(data)) {
    return new Uint8Array(data.buffer, data.byteOffset, data.byteLength);
  }
  return null;
}

export class WebSSHRTCTransport {
  private pc: RTCPeerConnection | null = null;
  private ptyChannel: RTCDataChannel | null = null;
  private sftpChannel: RTCDataChannel | null = null;
  private sftpOpenPromise: Promise<RTCDataChannel> | null = null;
  private connectAbort: AbortController | null = null;
  private opts: WebSSHRTCConnectOptions | null = null;

  private closed = false;
  private connected = false;
  private disconnectedNotified = false;
  private terminalEnded = false;

  private pingTimer: number | null = null;
  private disconnectTimer: number | null = null;
  private lastPingClientTs = 0;
  private lastPingPerfMs = 0;

  private connectionId = '';
  private hostKeyFP = '';
  private candidateKind: WebSSHCandidateKind = 'unknown';
  private remoteAddr: string | undefined;
  private protocol: string | undefined;
  private rttMs: number | null = null;

  private nextReqId = 1;
  private pendingSFTP = new Map<number, PendingSFTPRequest>();

  isOpen(): boolean {
    return !this.closed && this.ptyChannel?.readyState === 'open';
  }

  isSFTPReady(): boolean {
    return !this.closed && this.sftpChannel?.readyState === 'open';
  }

  getConnectionId(): string {
    return this.connectionId;
  }

  getHostKeyFP(): string {
    return this.hostKeyFP;
  }

  getStatsInfo(): WebSSHRTCStatsInfo {
    return {
      transport: 'webrtc',
      candidateKind: this.candidateKind,
      remoteAddr: this.remoteAddr,
      protocol: this.protocol,
      rttMs: this.rttMs,
      wsRttMs: null,
      upstreamRttMs: null,
    };
  }

  async connect(opts: WebSSHRTCConnectOptions): Promise<WebSSHRTCConnectResult> {
    if (this.closed || this.pc) {
      throw new Error('WebRTC 传输实例不可重复连接');
    }
    if (!isWebRTCDataChannelSupported()) {
      throw new Error('当前浏览器不支持 WebRTC DataChannel');
    }

    this.opts = opts;
    const timeoutMs = Math.max(800, opts.timeoutMs ?? RTC_DEFAULT_CONNECT_TIMEOUT_MS);
    const deadlineAt = performance.now() + timeoutMs;
    const abortCtrl = new AbortController();
    this.connectAbort = abortCtrl;

    let connectTimer: number | null = null;
    const timeoutPromise = new Promise<never>((_resolve, reject) => {
      connectTimer = window.setTimeout(() => {
        abortCtrl.abort();
        reject(new Error('WebRTC 直连建立超时'));
      }, timeoutMs);
    });

    const stunUrls = Array.isArray(opts.stunServers)
      ? opts.stunServers.map((s) => s.trim()).filter(Boolean)
      : [];

    const pc = new RTCPeerConnection({
      iceServers: stunUrls.length > 0 ? [{ urls: stunUrls }] : [],
    });
    this.pc = pc;

    const pty = pc.createDataChannel('pty', { ordered: true });
    pty.binaryType = 'arraybuffer';
    pty.bufferedAmountLowThreshold = RTC_BUFFERED_LOW_THRESHOLD;
    this.ptyChannel = pty;

    // 提前监听消息，确保 onopen 瞬间下发的 ready 与首屏输出帧不丢失
    pty.onmessage = (ev) => {
      this.handlePTYMessage(ev.data);
    };

    const ptyOpenPromise = new Promise<void>((resolve, reject) => {
      if (pty.readyState === 'open') {
        resolve();
        return;
      }
      let settled = false;
      const cleanup = () => {
        pty.removeEventListener('open', onOpen);
        pty.removeEventListener('close', onClose);
        pty.removeEventListener('error', onError);
        pc.removeEventListener('iceconnectionstatechange', onState);
        pc.removeEventListener('connectionstatechange', onState);
        abortCtrl.signal.removeEventListener('abort', onAbort);
      };
      const done = (err?: Error) => {
        if (settled) return;
        settled = true;
        cleanup();
        if (err) reject(err);
        else resolve();
      };
      const onOpen = () => done();
      const onClose = () => done(new Error('WebRTC 终端通道未就绪即关闭'));
      const onError = () => done(new Error('WebRTC 终端通道建立异常'));
      const onState = () => {
        if (pc.iceConnectionState === 'failed' || pc.connectionState === 'failed') {
          done(new Error('WebRTC ICE 连通性检查失败'));
        } else if (pc.connectionState === 'closed' || pc.iceConnectionState === 'closed') {
          done(new Error('WebRTC 连接已关闭'));
        }
      };
      const onAbort = () => done(new Error('WebRTC 直连建立已取消'));

      pty.addEventListener('open', onOpen, { once: true });
      pty.addEventListener('close', onClose, { once: true });
      pty.addEventListener('error', onError, { once: true });
      pc.addEventListener('iceconnectionstatechange', onState);
      pc.addEventListener('connectionstatechange', onState);
      abortCtrl.signal.addEventListener('abort', onAbort, { once: true });
    });

    try {
      const handshake = async (): Promise<WebSSHRTCConnectResult> => {
        const offer = await pc.createOffer();
        if (this.closed || abortCtrl.signal.aborted) {
          throw new Error('WebRTC 直连建立已取消');
        }
        await pc.setLocalDescription(offer);

        const remainingForGather = Math.max(150, Math.min(RTC_ICE_GATHER_MAX_MS, deadlineAt - performance.now() - 400));
        await waitForICEGathering(pc, RTC_ICE_GATHER_GRACE_MS, remainingForGather, abortCtrl.signal);
        if (this.closed || abortCtrl.signal.aborted) {
          throw new Error('WebRTC 直连建立已取消');
        }

        const offerSdp = pc.localDescription?.sdp || offer.sdp || '';
        if (!offerSdp) {
          throw new Error('未能生成有效的 WebRTC Offer SDP');
        }

        const sessionId = opts.sessionId;
        const answer = await apiFetch<WebRTCOfferResponse>(
          `/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}/webrtc/offer`,
          {
            method: 'POST',
            credentials: 'include',
            signal: abortCtrl.signal,
            body: JSON.stringify({
              offer_sdp: offerSdp,
              cols: Math.max(1, Math.round(opts.cols)),
              rows: Math.max(1, Math.round(opts.rows)),
              term: opts.term || 'xterm-256color',
            }),
          }
        );
        if (this.closed || abortCtrl.signal.aborted) {
          throw new Error('WebRTC 直连建立已取消');
        }
        if (!answer?.answer_sdp) {
          throw new Error('远端未返回有效的 WebRTC Answer SDP');
        }

        this.connectionId = answer.connection_id || '';
        this.hostKeyFP = answer.host_key_fp || '';

        await pc.setRemoteDescription({ type: 'answer', sdp: answer.answer_sdp });
        await ptyOpenPromise;
        if (this.closed || abortCtrl.signal.aborted) {
          throw new Error('WebRTC 直连建立已取消');
        }

        return {
          sessionId: answer.session_id || sessionId,
          connectionId: this.connectionId,
          hostKeyFP: this.hostKeyFP,
          candidateCount: typeof answer.candidate_count === 'number' ? answer.candidate_count : 0,
        };
      };

      const result = await Promise.race([handshake(), timeoutPromise]);
      if (connectTimer !== null) {
        window.clearTimeout(connectTimer);
        connectTimer = null;
      }
      this.connectAbort = null;
      this.connected = true;
      this.attachRuntimeMonitors(pc, pty);
      this.sendPing();
      void this.refreshStats();
      this.pingTimer = window.setInterval(() => {
        if (!this.isOpen()) return;
        this.sendPing();
        if (!this.remoteAddr || this.candidateKind === 'unknown') {
          void this.refreshStats();
        }
      }, RTC_PING_INTERVAL_MS);
      return result;
    } catch (err) {
      if (connectTimer !== null) {
        window.clearTimeout(connectTimer);
        connectTimer = null;
      }
      this.connectAbort = null;
      this.close();
      throw err;
    }
  }

  private attachRuntimeMonitors(pc: RTCPeerConnection, pty: RTCDataChannel): void {
    const clearDisconnectTimer = () => {
      if (this.disconnectTimer !== null) {
        window.clearTimeout(this.disconnectTimer);
        this.disconnectTimer = null;
      }
    };

    const handleConnState = () => {
      if (this.closed || !this.connected || this.terminalEnded) return;
      const cs = pc.connectionState;
      const ics = pc.iceConnectionState;
      if (cs === 'connected' || ics === 'connected' || ics === 'completed') {
        clearDisconnectTimer();
        if (!this.remoteAddr) {
          void this.refreshStats();
        }
        return;
      }
      if (cs === 'failed' || ics === 'failed' || cs === 'closed' || ics === 'closed') {
        clearDisconnectTimer();
        this.emitDisconnected('WebRTC 直连已中断');
        return;
      }
      if ((cs === 'disconnected' || ics === 'disconnected') && this.disconnectTimer === null) {
        this.disconnectTimer = window.setTimeout(() => {
          this.disconnectTimer = null;
          if (this.closed || !this.connected || this.terminalEnded) return;
          const curCs = pc.connectionState;
          const curIcs = pc.iceConnectionState;
          if (curCs !== 'connected' && curIcs !== 'connected' && curIcs !== 'completed') {
            this.emitDisconnected('WebRTC 直连超时未恢复');
          }
        }, RTC_DISCONNECT_GRACE_MS);
      }
    };

    pc.addEventListener('connectionstatechange', handleConnState);
    pc.addEventListener('iceconnectionstatechange', handleConnState);
    pty.addEventListener('close', () => {
      if (this.closed || !this.connected || this.terminalEnded) return;
      clearDisconnectTimer();
      this.emitDisconnected('WebRTC 终端通道已关闭');
    });
  }

  private emitDisconnected(reason: string): void {
    if (this.disconnectedNotified || this.closed) return;
    this.disconnectedNotified = true;
    this.opts?.onDisconnected?.(reason);
  }

  private emitStats(): void {
    if (this.closed) return;
    this.opts?.onStats?.(this.getStatsInfo());
  }

  private sendPing(): void {
    const pty = this.ptyChannel;
    if (this.closed || !pty || pty.readyState !== 'open') return;
    const nowMs = Date.now();
    this.lastPingClientTs = nowMs;
    this.lastPingPerfMs = performance.now();
    try {
      sendDCBytes(pty, encodeWSPingFrame(nowMs));
    } catch {
      // 通道正在关闭时由 onclose / connectionstatechange 统一收敛
    }
  }

  private async refreshStats(): Promise<void> {
    const pc = this.pc;
    if (this.closed || !pc || typeof pc.getStats !== 'function') return;
    try {
      const report = await pc.getStats();
      if (this.closed || this.pc !== pc) return;

      let selectedPairId = '';
      const pairs: any[] = [];
      const remotes = new Map<string, any>();
      const locals = new Map<string, any>();

      report.forEach((stat: any) => {
        if (!stat || typeof stat.type !== 'string') return;
        if (stat.type === 'transport' && typeof stat.selectedCandidatePairId === 'string') {
          selectedPairId = stat.selectedCandidatePairId;
        } else if (stat.type === 'candidate-pair') {
          pairs.push(stat);
        } else if (stat.type === 'remote-candidate') {
          remotes.set(stat.id, stat);
        } else if (stat.type === 'local-candidate') {
          locals.set(stat.id, stat);
        }
      });

      const activePair =
        (selectedPairId ? pairs.find((p) => p.id === selectedPairId) : undefined) ??
        pairs.find((p) => p.state === 'succeeded' && p.nominated) ??
        pairs.find((p) => p.nominated) ??
        pairs.find((p) => p.state === 'succeeded');

      if (!activePair) return;
      const remote = remotes.get(activePair.remoteCandidateId);
      const local = locals.get(activePair.localCandidateId);
      const rawAddr = (remote?.address || remote?.ip || '') as string;
      const port = typeof remote?.port === 'number' ? remote.port : undefined;
      const proto = (remote?.protocol || local?.protocol || '') as string;

      if (rawAddr) {
        this.candidateKind = classifyCandidateKind(rawAddr);
        this.remoteAddr = formatEndpoint(rawAddr, port);
      }
      if (proto) {
        this.protocol = proto.toLowerCase();
      }
      if (
        this.rttMs === null &&
        typeof activePair.currentRoundTripTime === 'number' &&
        Number.isFinite(activePair.currentRoundTripTime) &&
        activePair.currentRoundTripTime >= 0
      ) {
        this.rttMs = Math.max(1, Math.round(activePair.currentRoundTripTime * 1000));
      }
      this.emitStats();
    } catch {
      // 忽略个别浏览器在连接切换期的 getStats 瞬时异常
    }
  }

  private handlePTYMessage(rawData: unknown): void {
    if (this.closed) return;
    const view = toUint8View(rawData);
    if (!view || view.byteLength === 0) return;
    const frame = decodeWSFrame(view);
    if (frame.kind === 'data') {
      this.opts?.onData(frame.data, frame.endSeq);
      return;
    }
    if (frame.kind !== 'control') return;
    const payload = frame.payload;
    const kind = payload.type;
    if (kind === 'ready') {
      this.opts?.onReady?.(payload);
      return;
    }
    if (kind === 'pong') {
      let measured: number | null = null;
      const echoTs = payload.echo_ts;
      if (typeof echoTs === 'number' && Number.isFinite(echoTs)) {
        if (this.lastPingClientTs > 0 && echoTs === this.lastPingClientTs && this.lastPingPerfMs > 0) {
          measured = performance.now() - this.lastPingPerfMs;
        } else if (echoTs > 0) {
          measured = Date.now() - echoTs;
        }
      } else if (this.lastPingPerfMs > 0) {
        measured = performance.now() - this.lastPingPerfMs;
      }
      if (measured !== null && Number.isFinite(measured)) {
        const rtt = Math.max(1, Math.round(measured));
        this.lastPingClientTs = 0;
        this.lastPingPerfMs = 0;
        this.rttMs = rtt;
        this.opts?.onPong?.(rtt, payload);
        this.emitStats();
      }
      return;
    }
    if (kind === 'exit') {
      this.terminalEnded = true;
      const code = typeof payload.exit_code === 'number' ? payload.exit_code : null;
      const reason = typeof payload.reason === 'string' ? payload.reason : '';
      this.opts?.onExit?.(code, reason);
      return;
    }
    if (kind === 'error' && typeof payload.message === 'string') {
      this.opts?.onError?.(payload.message);
    }
  }

  sendInput(input: string | Uint8Array): void {
    const pty = this.ptyChannel;
    if (this.closed || !pty || pty.readyState !== 'open') return;
    const bytes = typeof input === 'string' ? textEncoder.encode(input) : input;
    if (bytes.byteLength === 0) return;
    for (let offset = 0; offset < bytes.byteLength; offset += RTC_MAX_CHUNK_BYTES) {
      const slice = bytes.subarray(offset, Math.min(offset + RTC_MAX_CHUNK_BYTES, bytes.byteLength));
      const frame = new Uint8Array(1 + slice.byteLength);
      frame[0] = WS_FRAME_DATA;
      frame.set(slice, 1);
      pty.send(frame);
    }
  }

  sendResize(cols: number, rows: number): void {
    const pty = this.ptyChannel;
    if (this.closed || !pty || pty.readyState !== 'open') return;
    const c = Math.round(cols);
    const r = Math.round(rows);
    if (c <= 0 || r <= 0) return;
    const payload = textEncoder.encode(JSON.stringify({ type: 'resize', cols: c, rows: r }));
    const frame = new Uint8Array(1 + payload.byteLength);
    frame[0] = WS_FRAME_CONTROL;
    frame.set(payload, 1);
    pty.send(frame);
  }

  async ensureSFTPChannel(): Promise<RTCDataChannel> {
    if (this.closed || !this.pc || !this.isOpen()) {
      throw new Error('WebRTC 直连尚未就绪');
    }
    if (this.sftpChannel && this.sftpChannel.readyState === 'open') {
      return this.sftpChannel;
    }
    if (this.sftpOpenPromise) {
      return this.sftpOpenPromise;
    }

    const pc = this.pc;
    const promise = new Promise<RTCDataChannel>((resolve, reject) => {
      let dc: RTCDataChannel;
      try {
        dc = pc.createDataChannel('sftp', { ordered: true });
      } catch (err: any) {
        reject(err instanceof Error ? err : new Error(String(err || '创建 WebRTC SFTP 通道失败')));
        return;
      }
      dc.binaryType = 'arraybuffer';
      dc.bufferedAmountLowThreshold = RTC_BUFFERED_LOW_THRESHOLD;
      this.sftpChannel = dc;

      let settled = false;
      const timer = window.setTimeout(() => {
        if (settled) return;
        settled = true;
        if (this.sftpChannel === dc) {
          this.sftpChannel = null;
        }
        try {
          dc.close();
        } catch {
          // 忽略关闭异常
        }
        reject(new Error('建立 WebRTC SFTP 通道超时'));
      }, RTC_SFTP_OPEN_TIMEOUT_MS);

      dc.onmessage = (ev) => {
        this.handleSFTPMessage(ev.data);
      };

      dc.onopen = () => {
        if (settled) return;
        settled = true;
        window.clearTimeout(timer);
        if (this.closed) {
          try {
            dc.close();
          } catch {
            // 忽略
          }
          reject(new Error('WebRTC 直连已关闭'));
          return;
        }
        resolve(dc);
      };

      dc.onclose = () => {
        if (this.sftpChannel === dc) {
          this.sftpChannel = null;
        }
        this.rejectAllPendingSFTP(new Error('WebRTC SFTP 通道已关闭'));
        if (!settled) {
          settled = true;
          window.clearTimeout(timer);
          reject(new Error('WebRTC SFTP 通道已关闭'));
        }
      };

      dc.onerror = () => {
        if (!settled) {
          settled = true;
          window.clearTimeout(timer);
          if (this.sftpChannel === dc) {
            this.sftpChannel = null;
          }
          reject(new Error('WebRTC SFTP 通道异常'));
        }
      };
    }).finally(() => {
      if (this.sftpOpenPromise === promise) {
        this.sftpOpenPromise = null;
      }
    });

    this.sftpOpenPromise = promise;
    return promise;
  }

  private allocReqId(): number {
    const id = this.nextReqId;
    this.nextReqId = id >= 0xfffffffe ? 1 : id + 1;
    return id;
  }

  private clearPending(reqId: number): PendingSFTPRequest | undefined {
    const entry = this.pendingSFTP.get(reqId);
    if (!entry) return undefined;
    if (entry.timer !== null) {
      window.clearTimeout(entry.timer);
      entry.timer = null;
    }
    this.pendingSFTP.delete(reqId);
    return entry;
  }

  private armPendingTimer(reqId: number, entry: PendingSFTPRequest): void {
    if (entry.timer !== null) {
      window.clearTimeout(entry.timer);
      entry.timer = null;
    }
    if (entry.timeoutMs <= 0) return;
    entry.timer = window.setTimeout(() => {
      const removed = this.clearPending(reqId);
      removed?.onFail(new Error('WebRTC SFTP 请求超时'));
    }, entry.timeoutMs);
  }

  private rejectAllPendingSFTP(err: Error): void {
    if (this.pendingSFTP.size === 0) return;
    const entries = Array.from(this.pendingSFTP.values());
    this.pendingSFTP.clear();
    for (const entry of entries) {
      if (entry.timer !== null) {
        window.clearTimeout(entry.timer);
      }
      entry.onFail(err);
    }
  }

  private handleSFTPMessage(rawData: unknown): void {
    if (this.closed) return;
    const view = toUint8View(rawData);
    if (!view || view.byteLength < SFTP_FRAME_HEADER_BYTES) return;
    const kind = view[0];
    const dv = new DataView(view.buffer, view.byteOffset, view.byteLength);
    const reqId = dv.getUint32(1, false);
    const entry = this.pendingSFTP.get(reqId);
    if (!entry) return;
    const payload = view.subarray(SFTP_FRAME_HEADER_BYTES);

    if (kind === SFTP_FRAME_RESP_CHUNK) {
      this.armPendingTimer(reqId, entry);
      entry.onChunk?.(payload);
      return;
    }
    if (kind === SFTP_FRAME_RESP_JSON_PART) {
      this.armPendingTimer(reqId, entry);
      const nextBytes = (entry.jsonPartsBytes ?? 0) + payload.byteLength;
      if (nextBytes > SFTP_MAX_RESP_JSON_BYTES) {
        this.clearPending(reqId);
        entry.onFail(new Error('WebRTC SFTP 响应 JSON 超出大小上限'));
        return;
      }
      if (!entry.jsonParts) entry.jsonParts = [];
      entry.jsonParts.push(payload.slice());
      entry.jsonPartsBytes = nextBytes;
      return;
    }
    if (kind === SFTP_FRAME_RESP_JSON) {
      try {
        let fullPayload = payload;
        if (entry.jsonParts && entry.jsonParts.length > 0) {
          const total = (entry.jsonPartsBytes ?? 0) + payload.byteLength;
          if (total > SFTP_MAX_RESP_JSON_BYTES) {
            this.clearPending(reqId);
            entry.onFail(new Error('WebRTC SFTP 响应 JSON 超出大小上限'));
            return;
          }
          const merged = new Uint8Array(total);
          let off = 0;
          for (const part of entry.jsonParts) {
            merged.set(part, off);
            off += part.byteLength;
          }
          merged.set(payload, off);
          entry.jsonParts = undefined;
          entry.jsonPartsBytes = 0;
          fullPayload = merged;
        }
        const parsed = JSON.parse(textDecoder.decode(fullPayload)) as SFTPRPCEnvelope;
        if (!parsed || typeof parsed !== 'object' || typeof parsed.ok !== 'boolean') {
          this.clearPending(reqId);
          entry.onFail(new Error('WebRTC SFTP 响应格式无效'));
          return;
        }
        entry.onJSON(parsed);
      } catch {
        this.clearPending(reqId);
        entry.onFail(new Error('解析 WebRTC SFTP 响应 JSON 失败'));
      }
    }
  }

  private async callSFTP<T = any>(reqBody: Record<string, any>, timeoutMs = RTC_SFTP_RPC_TIMEOUT_MS): Promise<T> {
    const dc = await this.ensureSFTPChannel();
    const reqId = this.allocReqId();
    const payload = textEncoder.encode(JSON.stringify(reqBody));
    const frame = encodeSFTPFrame(SFTP_FRAME_REQ_JSON, reqId, payload);

    await waitForBufferedLow(dc);

    return new Promise<T>((resolve, reject) => {
      const entry: PendingSFTPRequest = {
        timeoutMs,
        timer: null,
        onJSON: (env) => {
          this.clearPending(reqId);
          if (!env.ok) {
            reject(new Error(env.error || 'SFTP 操作失败'));
            return;
          }
          resolve(env.data as T);
        },
        onFail: (err) => reject(err),
      };
      this.pendingSFTP.set(reqId, entry);
      this.armPendingTimer(reqId, entry);
      try {
        dc.send(frame);
      } catch (err: any) {
        this.clearPending(reqId);
        reject(err instanceof Error ? err : new Error(String(err || '发送 SFTP 请求失败')));
      }
    });
  }

  list(path = '', showHidden = true): Promise<WebSSHSFTPListResponse> {
    return this.callSFTP<WebSSHSFTPListResponse>({
      op: 'list',
      path,
      show_hidden: showHidden,
    });
  }

  stat(path: string): Promise<WebSSHSFTPEntry> {
    return this.callSFTP<WebSSHSFTPEntry>({
      op: 'stat',
      path,
    });
  }

  read(
    path: string,
    offset = 0,
    maxBytes = 2 * 1024 * 1024,
    encoding = 'utf8'
  ): Promise<WebSSHSFTPReadResponse> {
    return this.callSFTP<WebSSHSFTPReadResponse>({
      op: 'read',
      path,
      offset,
      max_bytes: maxBytes,
      encoding,
    });
  }

  write(payload: WebSSHSFTPWritePayload): Promise<WebSSHSFTPWriteResponse> {
    return this.callSFTP<WebSSHSFTPWriteResponse>({
      op: 'write',
      ...payload,
    });
  }

  mkdir(path: string, parents = true, mode?: string): Promise<{ ok?: boolean; path?: string }> {
    const req: Record<string, any> = {
      op: 'mkdir',
      path,
      parents,
      recursive: parents,
    };
    if (mode) req.mode = mode;
    return this.callSFTP(req);
  }

  rename(oldPath: string, newPath: string): Promise<{ ok?: boolean; from?: string; to?: string }> {
    return this.callSFTP({
      op: 'rename',
      old_path: oldPath,
      new_path: newPath,
      from: oldPath,
      to: newPath,
    });
  }

  delete(path: string, recursive = false): Promise<{ ok?: boolean; path?: string }> {
    return this.callSFTP({
      op: 'delete',
      path,
      recursive,
    });
  }

  chmod(path: string, mode: string): Promise<{ ok?: boolean; path?: string; mode_octal?: string }> {
    return this.callSFTP({
      op: 'chmod',
      path,
      mode,
    });
  }

  async uploadFile(
    file: Blob,
    remotePath: string,
    options?: WebSSHSFTPUploadOptions
  ): Promise<WebSSHSFTPWriteResponse> {
    const signal = options?.signal;
    if (signal?.aborted) {
      throw createAbortError();
    }
    const dc = await this.ensureSFTPChannel();
    if (signal?.aborted) {
      throw createAbortError();
    }

    const reqId = this.allocReqId();
    const total = file.size;
    let streamError: Error | null = null;
    let begun = false;

    const sendAbortFrame = () => {
      if (!begun || dc.readyState !== 'open') return;
      begun = false;
      try {
        const body = textEncoder.encode(JSON.stringify({ op: 'upload_abort', path: remotePath }));
        dc.send(encodeSFTPFrame(SFTP_FRAME_REQ_JSON, reqId, body));
      } catch {
        // 通道已断开时忽略中止通知
      }
    };

    const beginReq: Record<string, any> = {
      op: 'upload_begin',
      path: remotePath,
      size: total,
      create_parents: Boolean(options?.mkdir),
    };
    if (options?.mode) {
      beginReq.mode = options.mode;
    }

    await waitForBufferedLow(dc, signal);

    await new Promise<void>((resolve, reject) => {
      const onAbort = () => {
        this.clearPending(reqId);
        reject(createAbortError());
      };
      const entry: PendingSFTPRequest = {
        timeoutMs: RTC_SFTP_RPC_TIMEOUT_MS,
        timer: null,
        onJSON: (env) => {
          signal?.removeEventListener('abort', onAbort);
          if (!env.ok) {
            this.clearPending(reqId);
            reject(new Error(env.error || '初始化直连上传失败'));
            return;
          }
          if (env.data && env.data.ready === false) {
            this.clearPending(reqId);
            reject(new Error('远端拒绝接收上传流'));
            return;
          }
          begun = true;
          // 保留 pending 槽位以即时捕获分片期间远端主动推送的失败回执
          entry.timeoutMs = 0;
          if (entry.timer !== null) {
            window.clearTimeout(entry.timer);
            entry.timer = null;
          }
          entry.onJSON = (earlyEnv) => {
            if (!earlyEnv.ok) {
              streamError = new Error(earlyEnv.error || '远端写入上传分片失败');
            }
          };
          entry.onFail = (err) => {
            streamError = err;
          };
          resolve();
        },
        onFail: (err) => {
          signal?.removeEventListener('abort', onAbort);
          reject(err);
        },
      };
      this.pendingSFTP.set(reqId, entry);
      this.armPendingTimer(reqId, entry);
      signal?.addEventListener('abort', onAbort, { once: true });
      try {
        const frame = encodeSFTPFrame(SFTP_FRAME_REQ_JSON, reqId, textEncoder.encode(JSON.stringify(beginReq)));
        dc.send(frame);
      } catch (err: any) {
        signal?.removeEventListener('abort', onAbort);
        this.clearPending(reqId);
        reject(err instanceof Error ? err : new Error(String(err || '发送上传握手失败')));
      }
    });

    let uploaded = 0;
    let lastReportAt = 0;
    const reportProgress = (force = false) => {
      if (!options?.onProgress) return;
      const now = performance.now();
      if (force || now - lastReportAt >= RTC_PROGRESS_THROTTLE_MS) {
        lastReportAt = now;
        options.onProgress(uploaded, total);
      }
    };

    try {
      for (let offset = 0; offset < total; offset += RTC_MAX_CHUNK_BYTES) {
        if (signal?.aborted) {
          throw createAbortError();
        }
        if (streamError) {
          throw streamError;
        }
        await waitForBufferedLow(dc, signal);
        if (streamError) {
          throw streamError;
        }
        const end = Math.min(offset + RTC_MAX_CHUNK_BYTES, total);
        const buf = await file.slice(offset, end).arrayBuffer();
        if (signal?.aborted) {
          throw createAbortError();
        }
        if (streamError) {
          throw streamError;
        }
        if (dc.readyState !== 'open') {
          throw new Error('WebRTC SFTP 通道在上传期间断开');
        }
        dc.send(encodeSFTPFrame(SFTP_FRAME_REQ_CHUNK, reqId, new Uint8Array(buf)));
        uploaded = end;
        reportProgress(uploaded >= total);
      }

      if (signal?.aborted) {
        throw createAbortError();
      }
      if (streamError) {
        throw streamError;
      }

      await waitForBufferedLow(dc, signal);

      const commitResp = await new Promise<WebSSHSFTPWriteResponse>((resolve, reject) => {
        const onAbort = () => {
          sendAbortFrame();
          this.clearPending(reqId);
          reject(createAbortError());
        };
        const entry: PendingSFTPRequest = {
          timeoutMs: RTC_SFTP_STREAM_IDLE_TIMEOUT_MS,
          timer: null,
          onJSON: (env) => {
            signal?.removeEventListener('abort', onAbort);
            this.clearPending(reqId);
            begun = false;
            if (!env.ok) {
              reject(new Error(env.error || '提交上传文件失败'));
              return;
            }
            resolve(env.data as WebSSHSFTPWriteResponse);
          },
          onFail: (err) => {
            signal?.removeEventListener('abort', onAbort);
            begun = false;
            reject(err);
          },
        };
        this.pendingSFTP.set(reqId, entry);
        this.armPendingTimer(reqId, entry);
        signal?.addEventListener('abort', onAbort, { once: true });
        try {
          const body = textEncoder.encode(
            JSON.stringify({ op: 'upload_commit', path: remotePath, size: total })
          );
          dc.send(encodeSFTPFrame(SFTP_FRAME_REQ_JSON, reqId, body));
        } catch (err: any) {
          signal?.removeEventListener('abort', onAbort);
          this.clearPending(reqId);
          reject(err instanceof Error ? err : new Error(String(err || '发送上传提交帧失败')));
        }
      });

      uploaded = total;
      reportProgress(true);
      return commitResp;
    } catch (err) {
      this.clearPending(reqId);
      sendAbortFrame();
      throw err;
    }
  }

  async downloadFile(
    remotePath: string,
    onProgress?: (received: number, total: number) => void
  ): Promise<WebSSHSFTPDownloadResult> {
    const dc = await this.ensureSFTPChannel();
    const reqId = this.allocReqId();
    const fallbackName = remotePath.split('/').pop() || 'download';
    const frame = encodeSFTPFrame(
      SFTP_FRAME_REQ_JSON,
      reqId,
      textEncoder.encode(JSON.stringify({ op: 'download', path: remotePath }))
    );

    await waitForBufferedLow(dc);

    return new Promise<WebSSHSFTPDownloadResult>((resolve, reject) => {
      const chunks: BlobPart[] = [];
      let fileName = fallbackName;
      let expectedSize = 0;
      let received = 0;
      let started = false;
      let lastReportAt = 0;

      const report = (force = false) => {
        if (!onProgress) return;
        const now = performance.now();
        if (force || now - lastReportAt >= RTC_PROGRESS_THROTTLE_MS) {
          lastReportAt = now;
          onProgress(received, expectedSize);
        }
      };

      const entry: PendingSFTPRequest = {
        timeoutMs: RTC_SFTP_STREAM_IDLE_TIMEOUT_MS,
        timer: null,
        onChunk: (chunk) => {
          if (chunk.byteLength === 0) return;
          // 复制切片剥离 5 字节帧头，避免 Blob 滞留多余内存
          const copy = new Uint8Array(chunk.byteLength);
          copy.set(chunk);
          chunks.push(copy);
          received += copy.byteLength;
          report(false);
        },
        onJSON: (env) => {
          if (!env.ok) {
            this.clearPending(reqId);
            reject(new Error(env.error || '直连下载文件失败'));
            return;
          }
          const data = env.data ?? {};
          if (typeof data.name === 'string' && data.name.trim()) {
            fileName = data.name.trim();
          }
          if (typeof data.size === 'number' && Number.isFinite(data.size) && data.size >= 0) {
            expectedSize = data.size;
          }
          if (!started && data.streaming && !data.eof) {
            started = true;
            this.armPendingTimer(reqId, entry);
            report(true);
            return;
          }
          if (data.eof || started) {
            this.clearPending(reqId);
            const finalSize = expectedSize > 0 ? expectedSize : received;
            received = finalSize;
            report(true);
            resolve({
              blob: new Blob(chunks, { type: 'application/octet-stream' }),
              name: fileName,
              size: finalSize,
              sha256: typeof data.sha256 === 'string' ? data.sha256 : undefined,
            });
            return;
          }
          started = true;
          this.armPendingTimer(reqId, entry);
        },
        onFail: (err) => reject(err),
      };

      this.pendingSFTP.set(reqId, entry);
      this.armPendingTimer(reqId, entry);
      try {
        dc.send(frame);
      } catch (err: any) {
        this.clearPending(reqId);
        reject(err instanceof Error ? err : new Error(String(err || '发送下载请求失败')));
      }
    });
  }

  close(): void {
    if (this.closed) return;
    this.closed = true;

    if (this.connectAbort) {
      this.connectAbort.abort();
      this.connectAbort = null;
    }
    if (this.pingTimer !== null) {
      window.clearInterval(this.pingTimer);
      this.pingTimer = null;
    }
    if (this.disconnectTimer !== null) {
      window.clearTimeout(this.disconnectTimer);
      this.disconnectTimer = null;
    }

    this.rejectAllPendingSFTP(new Error('WebRTC 直连已关闭'));
    this.sftpOpenPromise = null;

    const sftp = this.sftpChannel;
    this.sftpChannel = null;
    if (sftp) {
      sftp.onopen = null;
      sftp.onmessage = null;
      sftp.onclose = null;
      sftp.onerror = null;
      try {
        sftp.close();
      } catch {
        // 忽略关闭异常
      }
    }

    const pty = this.ptyChannel;
    this.ptyChannel = null;
    if (pty) {
      pty.onopen = null;
      pty.onmessage = null;
      pty.onclose = null;
      pty.onerror = null;
      try {
        pty.close();
      } catch {
        // 忽略关闭异常
      }
    }

    const pc = this.pc;
    this.pc = null;
    if (pc) {
      try {
        pc.close();
      } catch {
        // 忽略关闭异常
      }
    }
  }
}
