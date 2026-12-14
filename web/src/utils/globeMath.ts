// 3D 球面地球纯数学工具（零依赖、可用于浏览器与 Node 单元测试）
// 坐标系约定：单位球面，+Y 指向北极，+Z 指向本初子午线 (lon=0, lat=0)，+X 指向东经 90° (lon=90, lat=0)。

export type Vec3 = [number, number, number];

export type GlobeContinentRegionKey = 'NA' | 'EU' | 'APAC' | 'SA' | 'AF';

export type GlobeRegionKey = 'GLOBAL' | GlobeContinentRegionKey;

export interface GlobeCamera {
  /** 屏幕正中心对准的经度（度，-180 ~ 180） */
  lon: number;
  /** 屏幕正中心对准的纬度（度，-82 ~ 82） */
  lat: number;
  /** 缩放倍率（1.0 为默认整球适配） */
  zoom: number;
}

/** GLOBAL 视图默认缩放倍率（不强求显示整球，使主体大圆航线与节点标签更饱满清晰） */
export const DEFAULT_GLOBAL_GLOBE_ZOOM = 1.45;

const DEG2RAD = Math.PI / 180;
const RAD2DEG = 180 / Math.PI;

export function calcGlobeBaseRadius(w: number, h: number, compact: boolean): number {
  return Math.max(1, Math.min(w * (compact ? 0.45 : 0.485), h * (compact ? 0.44 : 0.475)));
}

/** Frame the rendered great-circle arc, leaving room for both endpoint labels. */
export function fitObservationRoute(
  from: { lon: number; lat: number }, to: { lon: number; lat: number },
  width: number, height: number, compact = false
): GlobeCamera {
  const arc = sampleGreatCircleArc(from, to, 48);
  const center = vec3ToLonLat(arc[24]);
  const basis = makeCameraBasis(center.lon, center.lat);
  let extentX = 0, extentY = 0;
  for (const [x, y, z] of arc) {
    const [sx, sy] = rotateVec3(x, y, z, basis);
    extentX = Math.max(extentX, Math.abs(sx));
    extentY = Math.max(extentY, Math.abs(sy));
  }
  const radius = calcGlobeBaseRadius(width, height, compact);
  const halfWidth = width / 2 - Math.min(48, width * 0.14);
  const halfHeight = height / 2 - Math.min(44, height * 0.16);
  const zoom = Math.min(3.5, halfWidth / (radius * Math.max(0.01, extentX)),
    halfHeight / (radius * Math.max(0.01, extentY)));
  return { ...center, zoom: Math.max(0.75, zoom) };
}

export function normalizeLon(lon: number): number {
  if (!Number.isFinite(lon)) return 0;
  let v = ((lon + 180) % 360 + 360) % 360 - 180;
  if (v === -180) v = 180;
  return v;
}

export function clampLat(lat: number, limit = 82): number {
  if (!Number.isFinite(lat)) return 0;
  return Math.max(-limit, Math.min(limit, lat));
}

/** 计算两个经度之间的最短有符号差值（度，-180 ~ 180），用于平滑缓动跨 ±180° 旋转 */
export function shortestLonDelta(fromLon: number, toLon: number): number {
  const diff = ((toLon - fromLon + 540) % 360) - 180;
  return diff < -180 ? diff + 360 : diff;
}

/** 经纬度（度）→ 单位球 3D 笛卡尔坐标 */
export function lonLatToVec3(lon: number, lat: number): Vec3 {
  const lam = lon * DEG2RAD;
  const phi = lat * DEG2RAD;
  const cosPhi = Math.cos(phi);
  return [cosPhi * Math.sin(lam), Math.sin(phi), cosPhi * Math.cos(lam)];
}

/** 3D 向量 → 经纬度（度） */
export function vec3ToLonLat(v: Vec3): { lon: number; lat: number } {
  const len = Math.hypot(v[0], v[1], v[2]) || 1;
  const x = v[0] / len;
  const y = Math.max(-1, Math.min(1, v[1] / len));
  const z = v[2] / len;
  return {
    lon: normalizeLon(Math.atan2(x, z) * RAD2DEG),
    lat: Math.asin(y) * RAD2DEG,
  };
}

export interface CameraBasis {
  sinLon: number;
  cosLon: number;
  sinLat: number;
  cosLat: number;
}

export function makeCameraBasis(lon: number, lat: number): CameraBasis {
  const lam = lon * DEG2RAD;
  const phi = lat * DEG2RAD;
  return {
    sinLon: Math.sin(lam),
    cosLon: Math.cos(lam),
    sinLat: Math.sin(phi),
    cosLat: Math.cos(phi),
  };
}

/**
 * 将世界单位球坐标旋转至相机坐标系：
 * - +X 向右，+Y 向上（Canvas 绘制时 y 取反），+Z 朝向观察者（z >= 0 为正面可见半球）。
 */
export function rotateVec3(x: number, y: number, z: number, b: CameraBasis): Vec3 {
  // 1. 绕 Y 轴旋转 -lon，使目标经度转至 +Z 平面
  const rx = x * b.cosLon - z * b.sinLon;
  const rz1 = x * b.sinLon + z * b.cosLon;
  // 2. 绕 X 轴旋转 +lat，使目标纬度抬至 +Z 轴正前方
  const ry = y * b.cosLat - rz1 * b.sinLat;
  const rz = y * b.sinLat + rz1 * b.cosLat;
  return [rx, ry, rz];
}

/** 两点间真实球面大圆角距离（弧度，0 ~ π） */
export function greatCircleAngle(from: { lon: number; lat: number }, to: { lon: number; lat: number }): number {
  const a = lonLatToVec3(from.lon, from.lat);
  const b = lonLatToVec3(to.lon, to.lat);
  const dot = Math.max(-1, Math.min(1, a[0] * b[0] + a[1] * b[1] + a[2] * b[2]));
  return Math.acos(dot);
}

/**
 * 按真实球面最短大圆航线（SLERP）采样 3D 飞线弧点：
 * - 例如 HKG(114.17°E, 22.32°N) → SJC(121.89°W, 37.34°N) 夹角 ~99.7°，天然东向跨越北太平洋，绝不绕非洲/大西洋；
 * - altitudeScale 为弧顶相对球半径的抬升比例；lateralOffset 用于同起终点多条中继线轻微侧偏防重叠。
 */
export function sampleGreatCircleArc(
  from: { lon: number; lat: number },
  to: { lon: number; lat: number },
  steps = 56,
  altitudeScale?: number,
  lateralOffset = 0
): Vec3[] {
  const a = lonLatToVec3(from.lon, from.lat);
  const b = lonLatToVec3(to.lon, to.lat);
  const dot = Math.max(-1, Math.min(1, a[0] * b[0] + a[1] * b[1] + a[2] * b[2]));
  const omega = Math.acos(dot);

  const count = Math.max(8, Math.round(steps));
  // 克制的球面大圆弧抬升，保持扁平矢量质感同时保留长距跨洋弧度层次
  const alt =
    altitudeScale !== undefined
      ? altitudeScale
      : Math.min(0.18, Math.max(0.02, omega * 0.085));

  // 计算垂直于大圆平面的单位法向量（用于极近对跖点兜底与多线侧偏）
  let nx = a[1] * b[2] - a[2] * b[1];
  let ny = a[2] * b[0] - a[0] * b[2];
  let nz = a[0] * b[1] - a[1] * b[0];
  let nLen = Math.hypot(nx, ny, nz);
  if (nLen < 1e-6) {
    // 几乎重合或对跖点：构造稳定正交向量（优先向北偏）
    nx = -a[2];
    ny = 0;
    nz = a[0];
    nLen = Math.hypot(nx, ny, nz);
    if (nLen < 1e-6) {
      nx = 1;
      ny = 0;
      nz = 0;
      nLen = 1;
    }
  }
  nx /= nLen;
  ny /= nLen;
  nz /= nLen;

  const sinOmega = Math.sin(omega);
  const pts: Vec3[] = new Array(count + 1);

  for (let i = 0; i <= count; i++) {
    const t = i / count;
    let vx: number;
    let vy: number;
    let vz: number;
    if (omega < 1e-4) {
      vx = a[0] + (b[0] - a[0]) * t;
      vy = a[1] + (b[1] - a[1]) * t;
      vz = a[2] + (b[2] - a[2]) * t;
    } else if (Math.abs(Math.PI - omega) < 1e-3) {
      // 严格对跖点：沿经由法向的半圆大圆弧插值
      const ca = Math.cos(t * Math.PI);
      const sa = Math.sin(t * Math.PI);
      vx = a[0] * ca + nx * sa;
      vy = a[1] * ca + ny * sa;
      vz = a[2] * ca + nz * sa;
    } else {
      const w0 = Math.sin((1 - t) * omega) / sinOmega;
      const w1 = Math.sin(t * omega) / sinOmega;
      vx = a[0] * w0 + b[0] * w1;
      vy = a[1] * w0 + b[1] * w1;
      vz = a[2] * w0 + b[2] * w1;
    }

    if (lateralOffset !== 0) {
      const sway = Math.sin(t * Math.PI) * lateralOffset * Math.min(0.16, Math.max(0.02, omega * 0.1));
      vx += nx * sway;
      vy += ny * sway;
      vz += nz * sway;
    }

    const vLen = Math.hypot(vx, vy, vz) || 1;
    const r = 1 + alt * Math.sin(t * Math.PI);
    pts[i] = [(vx / vLen) * r, (vy / vLen) * r, (vz / vLen) * r];
  }
  return pts;
}

/** 判定相机坐标系下的 3D 空间点是否被单位地球体遮挡（正交投影精确解析解） */
export function isOccludedByGlobe(rx: number, ry: number, rz: number, epsilon = 0.002): boolean {
  if (rz >= -epsilon) return false;
  return rx * rx + ry * ry < 1 - epsilon;
}

// Geographic limits for the centre of each regional inset (west, east, south, north).
// APAC's eastern limit is expressed continuously across the antimeridian.
const REGION_EXTENTS: Record<GlobeContinentRegionKey, readonly [number, number, number, number]> = {
  NA: [-168, -53, 8, 74],
  EU: [-25, 47, 35, 71],
  APAC: [60, 185, -47, 60],
  SA: [-82, -34, -56, 13],
  AF: [-25, 52, -35, 37],
};

export function constrainRegionCamera(region: GlobeContinentRegionKey, camera: GlobeCamera): GlobeCamera {
  const home = computeInitialGlobeCamera(region);
  if (camera.zoom <= home.zoom) return home;
  const [west, east, south, north] = REGION_EXTENTS[region];
  const fraction = 1 - home.zoom / camera.zoom;
  const clamp = (delta: number, min: number, max: number) =>
    Math.max(min * fraction, Math.min(max * fraction, delta));
  return {
    lon: normalizeLon(home.lon + clamp(shortestLonDelta(home.lon, camera.lon), west - home.lon, east - home.lon)),
    lat: home.lat + clamp(camera.lat - home.lat, south - home.lat, north - home.lat),
    zoom: camera.zoom,
  };
}

/** 根据关注大区与源/目标坐标智能计算 3D 地球默认朝向与缩放 */
export function computeInitialGlobeCamera(
  focusRegion: GlobeRegionKey,
  source?: { lon: number; lat: number },
  points: Array<{ lon: number; lat: number }> = []
): GlobeCamera {
  if (focusRegion === 'NA') {
    return { lon: -99, lat: 38, zoom: 1.85 };
  }
  if (focusRegion === 'EU') {
    return { lon: 11, lat: 49, zoom: 2.15 };
  }
  if (focusRegion === 'APAC') {
    return { lon: 118, lat: 24, zoom: 1.75 };
  }
  if (focusRegion === 'SA') {
    return { lon: -60, lat: -18, zoom: 1.75 };
  }
  if (focusRegion === 'AF') {
    return { lon: 20, lat: 2, zoom: 1.7 };
  }

  const validSource = source && (source.lat !== 0 || source.lon !== 0) ? source : undefined;
  const validPts = points.filter((p) => Number.isFinite(p.lat) && Number.isFinite(p.lon) && (p.lat !== 0 || p.lon !== 0));

  if (!validSource && validPts.length === 0) {
    return { lon: 115, lat: 28, zoom: DEFAULT_GLOBAL_GLOBE_ZOOM };
  }

  // 在 3D 单位球面上做加权向量平均（天然处理跨太平洋 ±180° 重心！）
  let sx = 0;
  let sy = 0;
  let sz = 0;
  if (validSource) {
    const sv = lonLatToVec3(validSource.lon, validSource.lat);
    const w = Math.max(1.8, validPts.length * 0.55);
    sx += sv[0] * w;
    sy += sv[1] * w;
    sz += sv[2] * w;
  }
  for (const p of validPts) {
    const pv = lonLatToVec3(p.lon, p.lat);
    sx += pv[0];
    sy += pv[1];
    sz += pv[2];
  }

  const len = Math.hypot(sx, sy, sz);
  if (len < 1e-4) {
    return validSource
      ? { lon: normalizeLon(validSource.lon), lat: clampLat(Math.max(18, validSource.lat), 52), zoom: DEFAULT_GLOBAL_GLOBE_ZOOM }
      : { lon: 115, lat: 28, zoom: DEFAULT_GLOBAL_GLOBE_ZOOM };
  }

  const center = vec3ToLonLat([sx, sy, sz]);
  // 限制 GLOBAL 默认仰角在 -42° ~ +48°，保持地球视觉端正舒适（同时让北半球欧亚+太平洋航线完整舒展）
  return {
    lon: center.lon,
    lat: Math.max(-42, Math.min(48, center.lat)),
    zoom: DEFAULT_GLOBAL_GLOBE_ZOOM,
  };
}

export interface FitGlobeCameraOptions {
  /** 允许的最小缩放倍率（默认 1.04，确保整球饱满） */
  minZoom?: number;
  /** 允许的最大缩放倍率（默认 2.45，近距如港/日/新回国仍保留周边地理轮廓） */
  maxZoom?: number;
  /** 球面投影填充系数（默认 0.72，为弧线抬升与城市标签留出优雅留白） */
  fillRatio?: number;
  /** 可选画布宽高比（w / h）；传入 >1.15 时按 X/Y 双轴分别适配，宽屏下横向跨洋航线不会被高度过度压缩 */
  aspect?: number;
  /** 宽屏双轴适配时的水平填充比例（默认 0.76） */
  horizontalFillRatio?: number;
  /** 宽屏双轴适配时的垂直填充比例（默认 0.78） */
  verticalFillRatio?: number;
  /** 默认仰角上限（默认 52°） */
  maxLat?: number;
  /** 默认仰角下限（默认 -32°） */
  minLat?: number;
}

/**
 * 在 3D 单位球面上为一组关键坐标（如源节点 + 北上广 + 全部真实途经跳点）计算最适合展示的定格相机视角：
 * - 天然正确处理跨 ±180° 太平洋航线（绝不会把东京-圣何塞误算到大西洋）；
 * - 通过球面最小包围圆迭代将中心拉向最远点，最大化正面可见余量并自动匹配舒适 zoom。
 */
export function computeFitGlobeCamera(
  points: ReadonlyArray<{ lon: number; lat: number }>,
  opts: FitGlobeCameraOptions = {}
): GlobeCamera {
  const minZoom = opts.minZoom ?? 1.04;
  const maxZoom = opts.maxZoom ?? 2.45;
  const fillRatio = opts.fillRatio ?? 0.72;
  const minLat = opts.minLat ?? -32;
  const maxLat = opts.maxLat ?? 52;

  const valid = points.filter(
    (p) => Number.isFinite(p.lat) && Number.isFinite(p.lon) && (p.lat !== 0 || p.lon !== 0)
  );
  if (valid.length === 0) {
    return { lon: 112, lat: 31, zoom: 1.85 };
  }

  const vecs = valid.map((p) => lonLatToVec3(p.lon, p.lat));
  if (vecs.length === 1) {
    return {
      lon: normalizeLon(valid[0].lon),
      lat: clampLat(Math.max(minLat, Math.min(maxLat, valid[0].lat))),
      zoom: Math.min(maxZoom, 2.0),
    };
  }

  // 1. 寻找球面角距离最远的一对点，以其大圆中点作为初始中心（对跨太平洋/欧亚双极分布远优于简单平均）
  let bestDot = 1;
  let ia = 0;
  let ib = 1;
  for (let i = 0; i < vecs.length; i++) {
    for (let j = i + 1; j < vecs.length; j++) {
      const d = vecs[i][0] * vecs[j][0] + vecs[i][1] * vecs[j][1] + vecs[i][2] * vecs[j][2];
      if (d < bestDot) {
        bestDot = d;
        ia = i;
        ib = j;
      }
    }
  }
  let cx = vecs[ia][0] + vecs[ib][0];
  let cy = vecs[ia][1] + vecs[ib][1];
  let cz = vecs[ia][2] + vecs[ib][2];
  let cLen = Math.hypot(cx, cy, cz);
  if (cLen < 1e-4) {
    // 接近对跖点时叠加全部向量平均（偏北半球）
    cx = vecs.reduce((s, v) => s + v[0], 0);
    cy = vecs.reduce((s, v) => s + v[1], 0) + 0.35;
    cz = vecs.reduce((s, v) => s + v[2], 0);
    cLen = Math.hypot(cx, cy, cz) || 1;
  }
  cx /= cLen;
  cy /= cLen;
  cz /= cLen;

  // 2. 轻量次梯度迭代（24 步）向当前最远点微调中心，收敛至紧凑球面最小包围圆
  for (let iter = 0; iter < 24; iter++) {
    let minDot = 2;
    let farIdx = 0;
    for (let i = 0; i < vecs.length; i++) {
      const d = cx * vecs[i][0] + cy * vecs[i][1] + cz * vecs[i][2];
      if (d < minDot) {
        minDot = d;
        farIdx = i;
      }
    }
    const step = 0.28 / (1 + iter * 0.22);
    cx += (vecs[farIdx][0] - cx) * step;
    cy += (vecs[farIdx][1] - cy) * step;
    cz += (vecs[farIdx][2] - cz) * step;
    const len = Math.hypot(cx, cy, cz) || 1;
    cx /= len;
    cy /= len;
    cz /= len;
  }

  const ll = vec3ToLonLat([cx, cy, cz]);
  const finalLon = normalizeLon(ll.lon);
  let finalLat = Math.max(minLat, Math.min(maxLat, ll.lat));

  // 3. 在最终相机正交投影平面上测量边界，精确换算带安全边界的饱满 zoom
  const aspect = opts.aspect;
  if (typeof aspect === 'number' && Number.isFinite(aspect) && aspect > 0) {
    // 双轴适配：先微调仰角使点集在屏幕上下居中（兼顾高纬度大圆弧向北抬升）
    let basis = makeCameraBasis(finalLon, finalLat);
    let minY = Infinity;
    let maxY = -Infinity;
    for (const v of vecs) {
      const [, ry] = rotateVec3(v[0], v[1], v[2], basis);
      if (ry < minY) minY = ry;
      if (ry > maxY) maxY = ry;
    }
    if (Number.isFinite(minY) && Number.isFinite(maxY)) {
      const midY = (minY + maxY) * 0.5;
      // 略微上移 ~1.2° 兼顾顶部大圆弧拱起，近距与远距都上下居中和谐
      const latShift = Math.asin(Math.max(-0.5, Math.min(0.5, midY))) * RAD2DEG - 1.2;
      finalLat = Math.max(minLat, Math.min(maxLat, finalLat + latShift * 0.85));
      basis = makeCameraBasis(finalLon, finalLat);
    }

    let maxAbsX = 0.10;
    let maxAbsY = 0.10;
    let maxProjR = 0.12;
    let hasHorizonPoint = false;
    for (const v of vecs) {
      const [rx, ry, rz] = rotateVec3(v[0], v[1], v[2], basis);
      const ax = Math.abs(rx);
      const ay = Math.abs(ry);
      const pr = Math.hypot(rx, ry);
      if (rz < 0.06) hasHorizonPoint = true;
      if (ax > maxAbsX) maxAbsX = ax;
      if (ay > maxAbsY) maxAbsY = ay;
      if (pr > maxProjR) maxProjR = pr;
    }

    // 与 Globe3DCanvas calcGlobeBaseRadius（baseR = Math.min(w * 0.485, h * 0.475)）全宽高比精确一致
    const normBaseR = Math.min(aspect * 0.485, 0.475);
    const halfWInBaseR = (aspect * 0.5) / normBaseR;
    const halfHInBaseR = 0.5 / normBaseR;
    const hFill = opts.horizontalFillRatio ?? 0.78;
    const vFill = opts.verticalFillRatio ?? 0.82;
    const isWide = aspect > 1.35;
    const arcLiftPadY = hasHorizonPoint
      ? isWide
        ? 0.085
        : 0.065
      : Math.min(0.11, 0.024 + maxProjR * 0.09);
    const padX = hasHorizonPoint
      ? isWide
        ? 0.08
        : 0.055
      : Math.min(0.075, 0.026 + maxProjR * 0.06);
    const zoomX = (halfWInBaseR * hFill) / Math.max(0.14, maxAbsX + padX);
    const zoomY = (halfHInBaseR * vFill) / Math.max(0.14, maxAbsY + arcLiftPadY);
    const idealZoom = Math.min(zoomX, zoomY);
    const zoom = Math.max(minZoom, Math.min(maxZoom, Math.round(idealZoom * 100) / 100));
    return { lon: finalLon, lat: finalLat, zoom };
  }

  const basis = makeCameraBasis(finalLon, finalLat);
  let maxProjR = 0.18;
  let hasHorizonPoint = false;
  for (const v of vecs) {
    const [rx, ry, rz] = rotateVec3(v[0], v[1], v[2], basis);
    const pr = Math.hypot(rx, ry);
    if (rz < 0.08) hasHorizonPoint = true;
    if (pr > maxProjR) maxProjR = pr;
  }
  // 留出飞线弧顶抬升空间（长距跨洋弧顶最高 ~1.15R）
  const effectiveR = hasHorizonPoint ? Math.max(maxProjR, 0.96) : Math.min(1.02, maxProjR + 0.07);
  const idealZoom = fillRatio / Math.max(0.24, effectiveR);
  const zoom = Math.max(minZoom, Math.min(maxZoom, Math.round(idealZoom * 100) / 100));

  return { lon: finalLon, lat: finalLat, zoom };
}

export interface GlobeShowcasePlan {
  /** 经最优路径排序后的站点索引（若为 pingPong 模式则在有节点区域内优雅往返，不绕空大洋） */
  order: number[];
  /** 是否覆盖全球多数经度（最大空白经度间隙 < 155°） */
  isGlobalSpread: boolean;
  /** 最大空白经度间隙（度） */
  maxLonGapDeg: number;
  /** 动态预览时的推荐饱满缩放倍率（放大地球局部弧面，不强求缩成整球） */
  focusZoom: number;
}

/**
 * 为全球骨干动态预览规划最优展示路径与饱满缩放倍率：
 * - 若最大空白经度间隙 < 155°（欧-亚-美等多洲环绕），从最大间隙之后出发按经度环游（配合近邻纬度顺滑衔接）；
 * - 若节点集中在地球某一侧（最大间隙 >= 155°），跳过无人大洋空白，采用来回摆渡序列（0..n-1..1）；
 * - 自动按节点球面跨度计算饱满的近景弧面 focusZoom（全球分布 1.52~1.72，区域分布 1.78~2.16）。
 */
export function planGlobeShowcaseRoute(
  points: ReadonlyArray<{ lon: number; lat: number }>
): GlobeShowcasePlan {
  const n = points.length;
  if (n === 0) {
    return { order: [], isGlobalSpread: false, maxLonGapDeg: 360, focusZoom: 1.65 };
  }
  if (n === 1) {
    return { order: [0], isGlobalSpread: false, maxLonGapDeg: 360, focusZoom: 2.05 };
  }

  // 按归一化经度升序排列
  const indexed = points.map((p, idx) => ({
    idx,
    lon: normalizeLon(p.lon),
    lat: clampLat(p.lat),
  }));
  indexed.sort((a, b) => (a.lon !== b.lon ? a.lon - b.lon : b.lat - a.lat));

  // 寻找环绕 360° 经度圆上的最大空白间隙
  let maxGap = -1;
  let gapAfterPos = 0;
  for (let i = 0; i < n; i++) {
    const cur = indexed[i];
    const next = indexed[(i + 1) % n];
    const gap = i + 1 < n ? next.lon - cur.lon : next.lon + 360 - cur.lon;
    if (gap > maxGap) {
      maxGap = gap;
      gapAfterPos = (i + 1) % n;
    }
  }

  // 从最大空白间隙后的第一个节点开始展开线性序列
  const linear: number[] = [];
  for (let k = 0; k < n; k++) {
    linear.push(indexed[(gapAfterPos + k) % n].idx);
  }

  // 对相邻经度非常接近（< 18°）的站点按最小球面角距做局部顺滑微调，避免南北反复折返
  for (let i = 1; i + 1 < linear.length; i++) {
    const prev = points[linear[i - 1]];
    const a = points[linear[i]];
    const b = points[linear[i + 1]];
    if (Math.abs(shortestLonDelta(a.lon, b.lon)) < 18) {
      const next = i + 2 < linear.length ? points[linear[i + 2]] : null;
      const keepCost =
        greatCircleAngle(prev, a) + greatCircleAngle(a, b) + (next ? greatCircleAngle(b, next) : 0);
      const swapCost =
        greatCircleAngle(prev, b) + greatCircleAngle(b, a) + (next ? greatCircleAngle(a, next) : 0);
      if (swapCost + 1e-4 < keepCost) {
        const tmp = linear[i];
        linear[i] = linear[i + 1];
        linear[i + 1] = tmp;
      }
    }
  }

  // 衡量南北半球与最大球面角距
  let minLat = 90;
  let maxLat = -90;
  let maxAngDeg = 0;
  for (let i = 0; i < n; i++) {
    if (points[i].lat < minLat) minLat = points[i].lat;
    if (points[i].lat > maxLat) maxLat = points[i].lat;
    for (let j = i + 1; j < n; j++) {
      const deg = greatCircleAngle(points[i], points[j]) * RAD2DEG;
      if (deg > maxAngDeg) maxAngDeg = deg;
    }
  }

  const isGlobalSpread = maxGap < 155;
  let order: number[];
  if (isGlobalSpread || n <= 2) {
    order = linear;
  } else {
    // 区域集群：优雅来回摆渡（如 FRA -> PEK -> HKG -> SIN -> NRT -> SIN -> HKG -> PEK），不绕空大洋
    order = [...linear, ...linear.slice(1, -1).reverse()];
  }

  // 饱满近景缩放：仅当全球多洲且跨南北半球极广时略收至 ~1.50，常规分布放大至 1.66~2.12 更有震撼力
  const hasBothHemispheres = minLat < -15 && maxLat > 25;
  let focusZoom: number;
  if (isGlobalSpread) {
    focusZoom = hasBothHemispheres ? 1.50 : maxAngDeg > 135 ? 1.60 : 1.72;
  } else if (maxAngDeg > 95) {
    focusZoom = 1.74;
  } else if (maxAngDeg > 55) {
    focusZoom = 1.90;
  } else {
    focusZoom = 2.12;
  }

  return {
    order,
    isGlobalSpread,
    maxLonGapDeg: Math.round(maxGap * 10) / 10,
    focusZoom,
  };
}

/** 屏幕坐标系下节点圆点及其 IATA 标签胶囊的禁遮挡包围盒 */
export interface GlobeAvoidRect {
  left: number;
  top: number;
  right: number;
  bottom: number;
}

export type GlobeFloatSide = 'right' | 'left' | 'bottom' | 'top';

export interface GlobeFloatingBoxResult {
  left: number;
  top: number;
  side: GlobeFloatSide;
  originX: 'left' | 'right';
  originY: 'top' | 'bottom';
  /** 仅当画布极小、四面均无法零重叠完整容纳时为 true */
  fallbackOverlap: boolean;
}

export interface PlaceGlobeFloatingBoxOptions {
  pad?: number;
  gapX?: number;
  gapY?: number;
  topSafe?: number;
  topSafeRightWidth?: number;
  preferRightMaxRatio?: number;
  verticalAlignRatio?: number;
  /** 若指定则水平放置时使用 anchorY + verticalOffset 作为期望顶边 */
  verticalOffset?: number;
}

export interface EstimateNodeAvoidRectOptions {
  labelPosition?: 'right' | 'top' | 'bottom' | 'left';
  hasMTR?: boolean;
  compact?: boolean;
  nodeSize?: number;
  isGateway?: boolean;
  cx?: number;
  globeR?: number;
}

/** 包含地名与 MTR 标签之间的间距，首帧避让和 Canvas 命中区共用。 */
export function globeMTRLabelWidth(compact: boolean): number {
  return compact ? 24 : 27;
}

/** 合并节点圆点（含外围高亮环余量）与标签胶囊矩形 */
export function mergeNodeAndLabelRect(
  sx: number,
  sy: number,
  dotR: number,
  labelRect?: GlobeAvoidRect | null
): GlobeAvoidRect {
  const baseLeft = sx - dotR;
  const baseTop = sy - dotR;
  const baseRight = sx + dotR;
  const baseBottom = sy + dotR;
  if (!labelRect) {
    return { left: baseLeft, top: baseTop, right: baseRight, bottom: baseBottom };
  }
  return {
    left: Math.min(baseLeft, labelRect.left),
    top: Math.min(baseTop, labelRect.top),
    right: Math.max(baseRight, labelRect.right),
    bottom: Math.max(baseBottom, labelRect.bottom),
  };
}

/**
 * 按 Globe3DCanvas 同源字体与边距公式估算节点圆点 + IATA 小标签的屏幕包围盒
 * （用于首帧未绘制标签前或小地图点击联动居中飞行时的零遮挡兜底）
 */
export function estimateNodeAvoidRect(
  sx: number,
  sy: number,
  label?: string,
  opts?: EstimateNodeAvoidRectOptions
): GlobeAvoidRect {
  const compact = Boolean(opts?.compact);
  const isGateway = Boolean(opts?.isGateway);
  const nodeSize = opts?.nodeSize ?? 5;
  const dotR = Math.max(6, nodeSize + (isGateway ? 5 : 3));
  const text = (label || '').trim();
  if (!text) {
    return { left: sx - dotR, top: sy - dotR, right: sx + dotR, bottom: sy + dotR };
  }

  const fontSize = compact ? 9.5 : 10.5;
  let textW = 0;
  for (let i = 0; i < text.length; i++) {
    textW += text.charCodeAt(i) <= 0x7f ? fontSize * 0.66 : fontSize * 1.05;
  }
  const padX = isGateway ? 6 : compact ? 4 : 5;
  const labelW = textW + padX * 2 + (opts?.hasMTR ? globeMTRLabelWidth(compact) : 0);
  const labelH = isGateway ? 18 : compact ? 15 : 17;
  const r = nodeSize + (isGateway ? 8 : 5);
  const pref =
    opts?.labelPosition ||
    (opts?.cx !== undefined && opts?.globeR !== undefined && sx > opts.cx + opts.globeR * 0.52
      ? 'left'
      : 'right');

  let labelRect: GlobeAvoidRect;
  if (pref === 'left') {
    labelRect = { left: sx - r - labelW, top: sy - labelH * 0.5, right: sx - r, bottom: sy + labelH * 0.5 };
  } else if (pref === 'top') {
    labelRect = { left: sx - labelW * 0.5, top: sy - r - labelH, right: sx + labelW * 0.5, bottom: sy - r };
  } else if (pref === 'bottom') {
    labelRect = { left: sx - labelW * 0.5, top: sy + r, right: sx + labelW * 0.5, bottom: sy + r + labelH };
  } else {
    labelRect = { left: sx + r, top: sy - labelH * 0.5, right: sx + r + labelW, bottom: sy + labelH * 0.5 };
  }
  return mergeNodeAndLabelRect(sx, sy, dotR, labelRect);
}

/** 计算两个轴对齐矩形的交集面积（<=0 表示不相交） */
export function computeRectOverlapArea(a: GlobeAvoidRect, b: GlobeAvoidRect): number {
  const ox = Math.min(a.right, b.right) - Math.max(a.left, b.left);
  if (ox <= 0) return 0;
  const oy = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
  if (oy <= 0) return 0;
  return ox * oy;
}

/**
 * 统一 3D 地球浮窗定位（tourCard / hover Tooltip / P4 点击详情）：
 * 优先在节点及其 IATA 小标签外缘水平展开（右 → 左），两侧放不下时垂直展开（下 → 上），
 * 仅在极小画布四面都放不下时退化为与禁遮挡区重叠面积最小的边界夹紧位置。
 */
export function placeGlobeFloatingBox(
  anchorX: number,
  anchorY: number,
  boxW: number,
  boxH: number,
  cardW: number,
  cardH: number,
  avoidRect?: GlobeAvoidRect | null,
  opts?: PlaceGlobeFloatingBoxOptions
): GlobeFloatingBoxResult {
  const pad = opts?.pad ?? 12;
  const gapX = opts?.gapX ?? 12;
  const gapY = opts?.gapY ?? 12;
  const topSafe = opts?.topSafe ?? pad;
  const topSafeRightWidth = opts?.topSafeRightWidth ?? 0;
  const preferRightMaxRatio = opts?.preferRightMaxRatio ?? 0.56;
  const verticalAlignRatio = opts?.verticalAlignRatio ?? 0.36;

  const avoid: GlobeAvoidRect = avoidRect ?? {
    left: anchorX - 8,
    top: anchorY - 8,
    right: anchorX + 8,
    bottom: anchorY + 8,
  };

  const effTopMin = (l: number) =>
    topSafeRightWidth > 0 && l + cardW > boxW - topSafeRightWidth ? Math.max(pad, topSafe) : pad;
  const clampX = (l: number) => Math.max(pad, Math.min(Math.max(pad, boxW - cardW - pad), l));
  const clampY = (t: number, l: number) => {
    const minT = effTopMin(l);
    const maxT = Math.max(minT, boxH - cardH - pad);
    return Math.max(minT, Math.min(maxT, t));
  };

  const rawHorizTop =
    opts?.verticalOffset !== undefined ? anchorY + opts.verticalOffset : anchorY - cardH * verticalAlignRatio;

  const rightLeft = avoid.right + gapX;
  const leftLeft = avoid.left - gapX - cardW;
  const canRight = rightLeft + cardW <= boxW - pad;
  const canLeft = leftLeft >= pad;

  const labelBiasLeft = anchorX - avoid.left > avoid.right - anchorX + 6;
  const rightBias = labelBiasLeft ? Math.max(preferRightMaxRatio, 0.62) : preferRightMaxRatio;

  if (canRight && (anchorX <= boxW * rightBias || !canLeft)) {
    const top = clampY(rawHorizTop, rightLeft);
    const originY: 'top' | 'bottom' = rawHorizTop + cardH > boxH - pad && top < rawHorizTop - 8 ? 'bottom' : 'top';
    return { left: rightLeft, top, side: 'right', originX: 'left', originY, fallbackOverlap: false };
  }
  if (canLeft) {
    const top = clampY(rawHorizTop, leftLeft);
    const originY: 'top' | 'bottom' = rawHorizTop + cardH > boxH - pad && top < rawHorizTop - 8 ? 'bottom' : 'top';
    return { left: leftLeft, top, side: 'left', originX: 'right', originY, fallbackOverlap: false };
  }

  const avoidMidX = (avoid.left + avoid.right) * 0.5;
  const centerLeft = clampX(avoidMidX - cardW * 0.5);
  const centerOriginX: 'left' | 'right' = anchorX < centerLeft + cardW * 0.5 ? 'left' : 'right';
  const belowTop = avoid.bottom + gapY;
  const aboveTop = avoid.top - gapY - cardH;
  const canBelow = belowTop + cardH <= boxH - pad;
  const canAbove = aboveTop >= effTopMin(centerLeft);

  if (canBelow && (anchorY <= boxH * 0.64 || !canAbove)) {
    return {
      left: centerLeft,
      top: belowTop,
      side: 'bottom',
      originX: centerOriginX,
      originY: 'top',
      fallbackOverlap: false,
    };
  }
  if (canAbove) {
    return {
      left: centerLeft,
      top: aboveTop,
      side: 'top',
      originX: centerOriginX,
      originY: 'bottom',
      fallbackOverlap: false,
    };
  }

  // 极端窄/矮画布兜底：在四个方向夹紧候选中取与禁遮挡区重叠面积最小者
  const paddedAvoid: GlobeAvoidRect = {
    left: avoid.left - 2,
    top: avoid.top - 2,
    right: avoid.right + 2,
    bottom: avoid.bottom + 2,
  };
  const rClamped = clampX(rightLeft);
  const lClamped = clampX(leftLeft);
  const candidates: Array<{
    side: GlobeFloatSide;
    left: number;
    top: number;
    originX: 'left' | 'right';
    originY: 'top' | 'bottom';
  }> = [
    { side: 'bottom', left: centerLeft, top: clampY(belowTop, centerLeft), originX: centerOriginX, originY: 'top' },
    { side: 'right', left: rClamped, top: clampY(rawHorizTop, rClamped), originX: 'left', originY: 'top' },
    { side: 'left', left: lClamped, top: clampY(rawHorizTop, lClamped), originX: 'right', originY: 'top' },
    { side: 'top', left: centerLeft, top: clampY(aboveTop, centerLeft), originX: centerOriginX, originY: 'bottom' },
  ];

  let best = candidates[0];
  let bestPaddedOv = Infinity;
  let bestRawOv = Infinity;
  for (const cand of candidates) {
    const rect: GlobeAvoidRect = {
      left: cand.left,
      top: cand.top,
      right: cand.left + cardW,
      bottom: cand.top + cardH,
    };
    const pOv = computeRectOverlapArea(rect, paddedAvoid);
    const rOv = computeRectOverlapArea(rect, avoid);
    if (pOv < bestPaddedOv - 0.5 || (Math.abs(pOv - bestPaddedOv) <= 0.5 && rOv < bestRawOv - 0.5)) {
      best = cand;
      bestPaddedOv = pOv;
      bestRawOv = rOv;
    }
  }

  return {
    left: best.left,
    top: best.top,
    side: best.side,
    originX: best.originX,
    originY: best.originY,
    fallbackOverlap: bestRawOv > 0,
  };
}

/**
 * 从已避让标签的 P3 巡航/悬停卡原地平滑展开 P4 详情浮窗：
 * 保持在节点+标签同侧生长（左侧卡片贴右缘向左生长，避免变宽后反噬遮挡小标签）；
 * 若展开后同侧空间不足则自动切换至无遮挡方向。
 */
export function placeAnchoredPopoverBox(
  anchorX: number,
  anchorY: number,
  boxW: number,
  boxH: number,
  cardW: number,
  cardH: number,
  avoidRect?: GlobeAvoidRect | null,
  anchorRect?: { left: number; top: number; width: number; height: number } | null,
  opts?: PlaceGlobeFloatingBoxOptions
): GlobeFloatingBoxResult {
  const pad = opts?.pad ?? 10;
  const gapX = opts?.gapX ?? 12;
  const gapY = opts?.gapY ?? 12;
  const topSafe = opts?.topSafe ?? pad;
  const topSafeRightWidth = opts?.topSafeRightWidth ?? 0;

  if (!anchorRect) {
    return placeGlobeFloatingBox(anchorX, anchorY, boxW, boxH, cardW, cardH, avoidRect, opts);
  }

  const effTopMin = (l: number) =>
    topSafeRightWidth > 0 && l + cardW > boxW - topSafeRightWidth ? Math.max(pad, topSafe) : pad;
  const clampX = (l: number) => Math.max(pad, Math.min(Math.max(pad, boxW - cardW - pad), l));
  const clampY = (t: number, l: number) => {
    const minT = effTopMin(l);
    const maxT = Math.max(minT, boxH - cardH - pad);
    return Math.max(minT, Math.min(maxT, t));
  };

  if (avoidRect) {
    const arRight = anchorRect.left + anchorRect.width;
    const arBottom = anchorRect.top + anchorRect.height;

    if (anchorRect.left >= avoidRect.right - 2) {
      const left = Math.max(anchorRect.left, avoidRect.right + gapX);
      if (left + cardW <= boxW - pad) {
        return {
          left,
          top: clampY(anchorRect.top, left),
          side: 'right',
          originX: 'left',
          originY: 'top',
          fallbackOverlap: false,
        };
      }
    } else if (arRight <= avoidRect.left + 2) {
      const rightEdge = Math.min(arRight, avoidRect.left - gapX);
      const left = rightEdge - cardW;
      if (left >= pad) {
        return {
          left,
          top: clampY(anchorRect.top, left),
          side: 'left',
          originX: 'right',
          originY: 'top',
          fallbackOverlap: false,
        };
      }
    } else if (anchorRect.top >= avoidRect.bottom - 2) {
      const left = clampX(anchorRect.left);
      const top = Math.max(anchorRect.top, avoidRect.bottom + gapY);
      if (top + cardH <= boxH - pad) {
        return {
          left,
          top,
          side: 'bottom',
          originX: anchorX < left + cardW * 0.5 ? 'left' : 'right',
          originY: 'top',
          fallbackOverlap: false,
        };
      }
    } else if (arBottom <= avoidRect.top + 2) {
      const left = clampX(anchorRect.left);
      const bottomEdge = Math.min(arBottom, avoidRect.top - gapY);
      const top = bottomEdge - cardH;
      if (top >= effTopMin(left)) {
        return {
          left,
          top,
          side: 'top',
          originX: anchorX < left + cardW * 0.5 ? 'left' : 'right',
          originY: 'bottom',
          fallbackOverlap: false,
        };
      }
    }
    return placeGlobeFloatingBox(anchorX, anchorY, boxW, boxH, cardW, cardH, avoidRect, opts);
  }

  const left = clampX(anchorRect.left);
  const top = clampY(anchorRect.top, left);
  return {
    left,
    top,
    side: left >= anchorX ? 'right' : 'left',
    originX: left >= anchorX ? 'left' : 'right',
    originY: 'top',
    fallbackOverlap: false,
  };
}
