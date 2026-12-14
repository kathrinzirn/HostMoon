export interface BandwidthIntervalPoint {
  second: number;
  elapsed_ms: number;
  bytes: number;
  mbps: number;
  retransmits?: number | null;
  loss_pct?: number | null;
  total_bytes: number;
}

export interface BandwidthSegmentTCPStats {
  from_host_id: string;
  from_host_name?: string;
  to_host_id: string;
  to_host_name?: string;
  family?: string;
  cc_algo?: string;
  retransmits?: number | null;
  bytes_sent?: number;
}

export interface BandwidthDirectionResult {
  direction: 'forward' | 'reverse';
  sender_host_id: string;
  sender_name?: string;
  receiver_host_id: string;
  receiver_name?: string;
  status: 'pending' | 'running' | 'completed' | 'cancelled' | 'failed';
  duration_ms: number;
  handshake_ms?: number;
  bytes: number;
  avg_mbps: number;
  peak_mbps: number;
  cc_algo?: string;
  retransmits?: number | null;
  segments?: BandwidthSegmentTCPStats[];
  sent_bytes?: number;
  send_mbps?: number;
  sent_packets?: number;
  recv_packets?: number;
  lost_packets?: number;
  loss_pct?: number | null;
  out_of_order?: number;
  duplicate_packets?: number;
  jitter_ms?: number | null;
  budget_reached?: boolean;
  intervals?: BandwidthIntervalPoint[];
  error?: string;
}

export interface BandwidthTestResult {
  test_id: string;
  source_host_id: string;
  source_host_name?: string;
  target_host_id: string;
  target_host_name?: string;
  protocol: 'tcp' | 'udp';
  target_mbps?: number;
  route_mode: 'direct' | 'relay';
  relay_host_id?: string;
  relay_host_name?: string;
  relay_iata?: string;
  direct_family?: string;
  segment_a_family?: string;
  segment_b_family?: string;
  duration_sec: number;
  status: 'running' | 'completed' | 'cancelled' | 'failed';
  current_phase?: 'forward' | 'reverse' | 'done';
  current_second?: number;
  total_bytes: number;
  relay_bytes?: number;
  forward?: BandwidthDirectionResult;
  reverse?: BandwidthDirectionResult;
  error?: string;
  started_at: string;
  finished_at?: string;
}

export function fmtMbps(v?: number | null): string {
  if (typeof v !== 'number' || !Number.isFinite(v) || v < 0) return '—';
  if (v >= 1000) return `${(v / 1000).toFixed(2)} Gbps`;
  if (v >= 100) return `${v.toFixed(1)} Mbps`;
  return `${v.toFixed(2)} Mbps`;
}

export function fmtTrafficBytes(bytes?: number | null): string {
  if (typeof bytes !== 'number' || !Number.isFinite(bytes) || bytes <= 0) return '0 MB';
  const kb = 1024;
  const mb = kb * 1024;
  const gb = mb * 1024;
  if (bytes >= gb) return `${(bytes / gb).toFixed(2)} GB`;
  if (bytes >= mb) return `${(bytes / mb).toFixed(1)} MB`;
  if (bytes >= kb) return `${(bytes / kb).toFixed(0)} KB`;
  return `${bytes} B`;
}

export function shortHostLabel(name?: string, fallback?: string): string {
  const s = (name || fallback || '').trim();
  if (!s) return '节点';
  return s.length > 16 ? `${s.slice(0, 15)}…` : s;
}

export function formatCCAlgo(algo?: string): string {
  const s = (algo || '').trim();
  return s || '—';
}

export function formatRetrans(val?: number | null): string {
  if (typeof val !== 'number' || !Number.isFinite(val)) return '—';
  return String(Math.max(0, Math.round(val)));
}

export function buildBandwidthChartData(res: BandwidthTestResult | null): {
  seconds: string[];
  forwardSeries: (number | null)[];
  reverseSeries: (number | null)[];
  forwardIntervals: Map<number, BandwidthIntervalPoint>;
  reverseIntervals: Map<number, BandwidthIntervalPoint>;
} {
  const MAX_POINTS = 120;
  // 按标称测速时长截断 X 轴上限，避免高重传链路 TCP 排空尾点（如 11s/12s）拉长坐标轴造成另一方向视觉“缺秒”
  const maxSec =
    res && typeof res.duration_sec === 'number' && Number.isFinite(res.duration_sec) && res.duration_sec > 0
      ? Math.min(3600, Math.floor(res.duration_sec))
      : 3600;
  const fwdList = res?.forward?.intervals || [];
  const revList = res?.reverse?.intervals || [];
  const fwdMap = new Map<number, BandwidthIntervalPoint>();
  const revMap = new Map<number, BandwidthIntervalPoint>();
  const secSet = new Set<number>();

  for (const pt of fwdList) {
    if (!Number.isFinite(pt.second) || pt.second < 1 || pt.second > maxSec) continue;
    fwdMap.set(pt.second, pt);
    secSet.add(pt.second);
    if (secSet.size >= MAX_POINTS) break;
  }
  for (const pt of revList) {
    if (!Number.isFinite(pt.second) || pt.second < 1 || pt.second > maxSec) continue;
    revMap.set(pt.second, pt);
    if (secSet.size < MAX_POINTS || secSet.has(pt.second)) {
      secSet.add(pt.second);
    }
  }

  // 仅遍历实际出现并排序的有界秒数集合，杜绝异常超大秒数拖死浏览器主线程
  const sortedSecs = Array.from(secSet).sort((a, b) => a - b).slice(0, MAX_POINTS);
  const seconds: string[] = [];
  const forwardSeries: (number | null)[] = [];
  const reverseSeries: (number | null)[] = [];
  for (const s of sortedSecs) {
    seconds.push(`${s}s`);
    forwardSeries.push(fwdMap.has(s) ? Number(fwdMap.get(s)!.mbps.toFixed(2)) : null);
    reverseSeries.push(revMap.has(s) ? Number(revMap.get(s)!.mbps.toFixed(2)) : null);
  }
  return { seconds, forwardSeries, reverseSeries, forwardIntervals: fwdMap, reverseIntervals: revMap };
}
