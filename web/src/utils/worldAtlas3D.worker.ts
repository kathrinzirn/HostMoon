import { feature } from 'topojson-client';
import { lonLatToVec3 } from './globeMath';

export type WorldAtlasWorkerDetail = '50m' | '110m';

export interface WorldAtlasWorkerRequest {
  id: number;
  detail: WorldAtlasWorkerDetail;
  url: string;
}

export type PackedWorldAtlasResponse =
  | {
      id: number;
      detail: WorldAtlasWorkerDetail;
      ok: true;
      /** 所有陆地外环连续拼接的扁平 3D 单位球顶点 [x0, y0, z0, ...] */
      vertices: Float32Array<ArrayBuffer>;
      /** 每个陆地外环对应的顶点数 */
      counts: Uint32Array<ArrayBuffer>;
      /** 每个陆地外环的 5 元包围球元数据 [cx, cy, cz, sinRadius, cullDot] */
      bounds: Float32Array<ArrayBuffer>;
      /** 每个陆地外环的标记位：bit 0 = isAntarctica */
      flags: Uint8Array<ArrayBuffer>;
    }
  | {
      id: number;
      detail: WorldAtlasWorkerDetail;
      ok: false;
      stage: 'network' | 'decode';
      error: string;
    };

interface AtlasWorkerScope {
  onmessage: ((event: MessageEvent<WorldAtlasWorkerRequest>) => void) | null;
  postMessage: (message: PackedWorldAtlasResponse, transfer: Transferable[]) => void;
}

interface RawRing3D {
  xyz: Float32Array;
  count: number;
  cx: number;
  cy: number;
  cz: number;
  sinRadius: number;
  cullDot: number;
  isAntarctica: boolean;
}

function buildRawRing3D(coords: unknown, isAntarctica: boolean): RawRing3D | null {
  if (!Array.isArray(coords) || coords.length < 4) return null;
  // 去掉末尾与起点重复的点再按索引循环，保证闭合边无零长退化
  let n = coords.length;
  const first = coords[0];
  const last = coords[n - 1];
  if (first && last && first[0] === last[0] && first[1] === last[1]) {
    n--;
  }
  if (n < 3) return null;

  const xyz = new Float32Array(n * 3);
  let sx = 0;
  let sy = 0;
  let sz = 0;
  for (let i = 0; i < n; i++) {
    const pt = coords[i];
    const lon = Number(pt?.[0] ?? 0);
    const lat = Number(pt?.[1] ?? 0);
    const v = lonLatToVec3(lon, lat);
    const off = i * 3;
    xyz[off] = v[0];
    xyz[off + 1] = v[1];
    xyz[off + 2] = v[2];
    sx += v[0];
    sy += v[1];
    sz += v[2];
  }

  const sLen = Math.hypot(sx, sy, sz);
  if (sLen < 1e-6) {
    // 极大环跨整个半球，不做背面剔除
    return { xyz, count: n, cx: 0, cy: 1, cz: 0, sinRadius: 1, cullDot: -1.1, isAntarctica };
  }
  const cx = sx / sLen;
  const cy = sy / sLen;
  const cz = sz / sLen;

  let minDot = 1;
  for (let i = 0; i < n; i++) {
    const off = i * 3;
    const d = xyz[off] * cx + xyz[off + 1] * cy + xyz[off + 2] * cz;
    if (d < minDot) minDot = d;
  }
  const maxAngle = Math.acos(Math.max(-1, Math.min(1, minDot)));
  // 若角半径 >= 90° 则不剔除
  const sinRadius = maxAngle >= Math.PI * 0.49 ? 1 : Math.sin(maxAngle);
  const cullDot = maxAngle >= Math.PI * 0.49 ? -1.1 : -sinRadius - 0.02;
  return { xyz, count: n, cx, cy, cz, sinRadius, cullDot, isAntarctica };
}

function compileTopoToPacked(topo: any): {
  vertices: Float32Array<ArrayBuffer>;
  counts: Uint32Array<ArrayBuffer>;
  bounds: Float32Array<ArrayBuffer>;
  flags: Uint8Array<ArrayBuffer>;
} {
  const fc = feature(topo, topo.objects.countries) as any;
  const rings: RawRing3D[] = [];
  let totalFloats = 0;

  for (const f of fc?.features || []) {
    const isAnt = String(f?.id) === '010' || f?.properties?.name === 'Antarctica';
    const geom = f?.geometry;
    if (!geom) continue;
    if (geom.type === 'Polygon') {
      const outer = geom.coordinates?.[0];
      const r = outer ? buildRawRing3D(outer, isAnt) : null;
      if (r) {
        rings.push(r);
        totalFloats += r.xyz.length;
      }
    } else if (geom.type === 'MultiPolygon') {
      for (const poly of geom.coordinates || []) {
        const outer = poly?.[0];
        const r = outer ? buildRawRing3D(outer, isAnt) : null;
        if (r) {
          rings.push(r);
          totalFloats += r.xyz.length;
        }
      }
    }
  }

  const ringCount = rings.length;
  const vertices = new Float32Array(totalFloats);
  const counts = new Uint32Array(ringCount);
  const bounds = new Float32Array(ringCount * 5);
  const flags = new Uint8Array(ringCount);

  let floatOffset = 0;
  for (let i = 0; i < ringCount; i++) {
    const r = rings[i];
    vertices.set(r.xyz, floatOffset);
    floatOffset += r.xyz.length;
    counts[i] = r.count;
    const b = i * 5;
    bounds[b] = r.cx;
    bounds[b + 1] = r.cy;
    bounds[b + 2] = r.cz;
    bounds[b + 3] = r.sinRadius;
    bounds[b + 4] = r.cullDot;
    flags[i] = r.isAntarctica ? 1 : 0;
  }

  return { vertices, counts, bounds, flags };
}

if (typeof globalThis !== 'undefined' && !('document' in globalThis)) {
  const workerSelf = globalThis as unknown as AtlasWorkerScope;
  workerSelf.onmessage = async (event: MessageEvent<WorldAtlasWorkerRequest>) => {
    const { id, detail, url } = event.data;
    let stage: 'network' | 'decode' = 'network';
    try {
      const resp = await fetch(url, { credentials: 'same-origin' });
      if (!resp.ok) {
        throw new Error(`HTTP ${resp.status}`);
      }
      stage = 'decode';
      const topo = await resp.json();
      const packed = compileTopoToPacked(topo);
      const transferables: Transferable[] = [
        packed.vertices.buffer,
        packed.counts.buffer,
        packed.bounds.buffer,
        packed.flags.buffer,
      ];
      workerSelf.postMessage(
        {
          id,
          detail,
          ok: true,
          vertices: packed.vertices,
          counts: packed.counts,
          bounds: packed.bounds,
          flags: packed.flags,
        },
        transferables
      );
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      workerSelf.postMessage(
        {
          id,
          detail,
          ok: false,
          stage,
          error: message,
        },
        []
      );
    }
  };
}
