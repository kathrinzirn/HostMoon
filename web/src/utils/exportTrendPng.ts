/**
 * 高清多图 PNG 纵向拼接。仅在原图尺寸不足时用当前 ECharts 实例重新栅格化。
 * - 导出前临时解除 `content-visibility: auto` 延迟绘制，确保滚出可视区的多张选中图表全部完整落图。
 */

interface ExportLegendItem {
  label: string;
  color: string;
}

interface ExportBadgeItem {
  text: string;
  color: string;
  bg: string;
  border: string;
}

interface ExportTableData {
  headers: string[];
  rows: Array<{
    dotColor?: string;
    cells: string[];
    lossWarn?: boolean;
  }>;
}

interface CapturedCard {
  kind: string;
  title: string;
  dotColor: string;
  accentColor: string;
  mode: string;
  badges: ExportBadgeItem[];
  summaryText: string;
  legend: ExportLegendItem[];
  table: ExportTableData | null;
  plotWidth: number;
  plotHeight: number;
  canvases: Array<{
    el: HTMLCanvasElement;
    dx: number;
    dy: number;
    dw: number;
    dh: number;
  }>;
  emptyText: string;
}

const LOSS_LEGEND: ReadonlyArray<{ label: string; color: string }> = [
  { label: '0%', color: '#22c55e' },
  { label: '≤1%', color: '#10b981' },
  { label: '≤3%', color: '#06b6d4' },
  { label: '≤5%', color: '#0284c7' },
  { label: '≤10%', color: '#2563eb' },
  { label: '≤15%', color: '#4f46e5' },
  { label: '≤20%', color: '#7c3aed' },
  { label: '≤50%', color: '#c026d3' },
  { label: '≤95%', color: '#dc2626' },
  { label: '>95%', color: '#7f1d1d' },
];

const FONT_SANS = '-apple-system, BlinkMacSystemFont, "SF Pro Text", "PingFang SC", "Microsoft YaHei", sans-serif';
const FONT_MONO = 'ui-monospace, SFMono-Regular, "SF Mono", Menlo, Consolas, monospace';

function formatStamp(d: Date, forFile = false): string {
  const pad = (n: number) => String(n).padStart(2, '0');
  const ymd = `${d.getFullYear()}${forFile ? '' : '-'}${pad(d.getMonth() + 1)}${forFile ? '' : '-'}${pad(d.getDate())}`;
  const hms = `${pad(d.getHours())}${forFile ? '' : ':'}${pad(d.getMinutes())}${forFile ? '' : ':'}${pad(d.getSeconds())}`;
  return forFile ? `${ymd}-${hms}` : `${ymd} ${hms}`;
}

function drawRoundedRect(
  ctx: CanvasRenderingContext2D,
  x: number,
  y: number,
  w: number,
  h: number,
  r: number,
): void {
  const rr = Math.min(r, w / 2, h / 2);
  ctx.beginPath();
  ctx.moveTo(x + rr, y);
  ctx.arcTo(x + w, y, x + w, y + h, rr);
  ctx.arcTo(x + w, y + h, x, y + h, rr);
  ctx.arcTo(x, y + h, x, y, rr);
  ctx.arcTo(x, y, x + w, y, rr);
  ctx.closePath();
}

function parseJsonSafe<T>(raw: string | undefined, fallback: T): T {
  if (!raw) return fallback;
  try {
    return JSON.parse(raw) as T;
  } catch {
    return fallback;
  }
}

function truncateText(ctx: CanvasRenderingContext2D, text: string, maxW: number): string {
  if (maxW <= 0) return '';
  if (ctx.measureText(text).width <= maxW) return text;
  const ellipsis = '…';
  let lo = 0;
  let hi = text.length;
  while (lo < hi) {
    const mid = Math.ceil((lo + hi) / 2);
    if (ctx.measureText(text.slice(0, mid) + ellipsis).width <= maxW) {
      lo = mid;
    } else {
      hi = mid - 1;
    }
  }
  return text.slice(0, lo) + ellipsis;
}

function nextFrame(): Promise<void> {
  return new Promise((resolve) => requestAnimationFrame(() => resolve()));
}

function readBadges(card: HTMLElement): ExportBadgeItem[] {
  const out: ExportBadgeItem[] = [];
  const row = card.querySelector<HTMLElement>('[data-export-badges-row]');
  if (!row) return out;
  const nodes = row.querySelectorAll<HTMLElement>('[data-export-badge], .rounded-full');
  const seen = new Set<string>();
  nodes.forEach((el) => {
    if (el.closest('[data-export-ignore]')) return;
    // 优先按语义取状态，不依赖圆角样式，也不要把内部的状态点当成另一枚徽章。
    if (!el.hasAttribute('data-export-badge') &&
        (el.closest('[data-export-badge]') || el.querySelector('[data-export-badge], .rounded-full'))) return;
    const text = (el.textContent || '').replace(/\s+/g, ' ').trim();
    if (!text || seen.has(text)) return;
    seen.add(text);
    const cs = window.getComputedStyle(el);
    out.push({
      text,
      color: cs.color || '#64748b',
      bg: cs.backgroundColor || 'transparent',
      border: cs.borderTopColor || 'rgba(148,163,184,0.3)',
    });
  });
  return out;
}

function captureCards(container: HTMLElement): CapturedCard[] {
  const nodes = Array.from(container.querySelectorAll<HTMLElement>('[data-export-chart-card]'));
  const cards: CapturedCard[] = [];

  for (const el of nodes) {
    const cs = window.getComputedStyle(el);
    if (cs.display === 'none' || cs.visibility === 'hidden') continue;
    const kind = el.dataset.exportChartCard || 'chart';
    const title = (el.dataset.exportTitle || '').trim();
    const dotColor = (el.dataset.exportDot || '').trim();
    const accentColor = (el.dataset.exportAccent || '').trim();
    const mode = (el.dataset.exportMode || '').trim();
    const badges = readBadges(el);
    const summaryEl = el.querySelector<HTMLElement>('[data-export-summary-row]');
    const summaryText = (el.dataset.exportSummary || (summaryEl?.children.length
      ? Array.from(summaryEl.children, node => node.textContent?.trim()).filter(Boolean).join('   ·   ')
      : summaryEl?.textContent || ''))
      .replace(/\s+/g, ' ')
      .trim();
    const legend = parseJsonSafe<ExportLegendItem[]>(el.dataset.exportLegend, []);
    const table = parseJsonSafe<ExportTableData | null>(el.dataset.exportTable, null);

    const rawCanvases = Array.from(el.querySelectorAll<HTMLCanvasElement>('canvas')).filter(
      (c) => c.width > 0 && c.height > 0 && c.getBoundingClientRect().width > 0 && c.getBoundingClientRect().height > 0,
    );

    let plotWidth = 0;
    let plotHeight = 0;
    const canvases: CapturedCard['canvases'] = [];
    if (rawCanvases.length > 0) {
      const rects = rawCanvases.map((c) => ({ c, r: c.getBoundingClientRect() }));
      const minL = Math.min(...rects.map((x) => x.r.left));
      const minT = Math.min(...rects.map((x) => x.r.top));
      const maxR = Math.max(...rects.map((x) => x.r.right));
      const maxB = Math.max(...rects.map((x) => x.r.bottom));
      plotWidth = Math.max(1, maxR - minL);
      plotHeight = Math.max(1, maxB - minT);
      for (const { c, r } of rects) {
        canvases.push({
          el: c,
          dx: r.left - minL,
          dy: r.top - minT,
          dw: r.width,
          dh: r.height,
        });
      }
    }

    cards.push({
      kind,
      title,
      dotColor,
      accentColor,
      mode,
      badges,
      summaryText,
      legend,
      table,
      plotWidth,
      plotHeight,
      canvases,
      emptyText: canvases.length === 0 ? '暂无有效图表画布数据' : '',
    });
  }

  return cards;
}

function layoutHeader(ctx: CanvasRenderingContext2D, card: CapturedCard, width: number) {
  const offset = card.dotColor ? 14 : 0;
  ctx.font = `600 13px ${FONT_SANS}`;
  const title = truncateText(ctx, card.title, width - offset);
  let x = offset + (title ? ctx.measureText(title).width + 8 : 0);
  let y = 0;
  ctx.font = `500 10px ${FONT_MONO}`;
  const badges = card.badges.map(badge => {
    const text = truncateText(ctx, badge.text, width - 14);
    const w = ctx.measureText(text).width + 14;
    if (x + w > width) {
      x = 0;
      y += 24;
    }
    const item = { ...badge, text, x, y, w };
    x += w + 6;
    return item;
  });
  return { title, badges, height: title || badges.length > 0 ? y + 26 : 0 };
}

function layoutLegendRows(
  ctx: CanvasRenderingContext2D,
  items: ExportLegendItem[],
  maxW: number,
): ExportLegendItem[][] {
  if (items.length === 0) return [];
  ctx.font = `500 11px ${FONT_SANS}`;
  const rows: ExportLegendItem[][] = [];
  let cur: ExportLegendItem[] = [];
  let x = 0;
  for (const it of items) {
    const w = 14 + ctx.measureText(it.label).width + 14;
    if (cur.length > 0 && x + w > maxW) {
      rows.push(cur);
      cur = [it];
      x = w;
    } else {
      cur.push(it);
      x += w;
    }
  }
  if (cur.length > 0) rows.push(cur);
  return rows;
}

export async function exportTrendChartsToPng(options: {
  container: HTMLElement;
  title?: string;
  filenamePrefix?: string;
}): Promise<{ exported: boolean; count: number }> {
  const { container, title = '链路质量分析', filenamePrefix = 'hostmoon-china-trend' } = options;
  const cvNodes = Array.from(container.querySelectorAll<HTMLElement>('[data-export-chart-card]'));
  const prevStyles = cvNodes.map((n) => ({
    node: n,
    cv: n.style.contentVisibility,
  }));
  for (const n of cvNodes) {
    n.style.contentVisibility = 'visible';
  }

  try {
    await nextFrame();
    await nextFrame();

    // 保持门户和地图的首屏延迟加载。图表 chunk 暂不可用时仍可合成现有画布。
    const core = await import('./echartsCore').catch(() => null);
    const cards = captureCards(container);
    if (cards.length === 0) {
      return { exported: false, count: 0 };
    }

    // 导出沿用当前面板的主题，图层、线路与丢包图例仍取原始颜色。
    const style = window.getComputedStyle(container);
    const color = (name: string) => style.getPropertyValue(`--hm-${name}`).trim();
    const palette = {
      pageBg: color('bg'),
      cardBg: color('surface-solid'),
      cardBorder: color('border'),
      text: color('text'),
      muted: color('muted'),
      tableHeadBg: color('panel-alt'),
      divider: color('border'),
      accent: color('accent'),
      ok: color('ok'),
      warn: color('warn'),
    };

    const outerPad = 24;
    const cardPadX = 18;
    const cardPadY = 16;
    const cardGap = 14;
    const headerH = 38;
    const maxPlotW = Math.max(...cards.map((c) => c.plotWidth), 0);
    const innerW = Math.round(Math.max(820, Math.min(1640, maxPlotW || container.clientWidth - 32)));
    const cardW = innerW + cardPadX * 2;
    const pageW = cardW + outerPad * 2;

    const measureCanvas = document.createElement('canvas');
    const mctx = measureCanvas.getContext('2d');
    if (!mctx) return { exported: false, count: 0 };

    const cardMetrics = cards.map((card) => {
      const header = layoutHeader(mctx, card, innerW);
      const titleRowH = header.height;
      const summaryRowH = card.summaryText ? 20 : 0;
      const legendRows = layoutLegendRows(mctx, card.legend, innerW);
      const legendH = legendRows.length > 0 ? legendRows.length * 19 + 4 : 0;
      const scale = card.plotWidth > 0 ? innerW / card.plotWidth : 1;
      const drawPlotH = card.plotHeight > 0 ? Math.round(card.plotHeight * scale) : 84;
      const tableH =
        card.table && card.table.rows.length > 0 ? 12 + 28 + card.table.rows.length * 28 : 0;
      const h =
        cardPadY * 2 +
        titleRowH +
        summaryRowH +
        legendH +
        (titleRowH || summaryRowH || legendH ? 8 : 0) +
        drawPlotH +
        tableH;
      return { card, header, scale, drawPlotH, legendRows, titleRowH, summaryRowH, legendH, tableH, h };
    });

    const hasSmokePing = cards.some((c) => c.kind === 'smokeping');
    const footerH = hasSmokePing ? 34 : 18;
    const totalCardsH =
      cardMetrics.reduce((acc, m) => acc + m.h, 0) + Math.max(0, cardMetrics.length - 1) * cardGap;
    const pageH = outerPad * 2 + headerH + totalCardsH + footerH;

    const rawDpr = Math.min(Math.max(window.devicePixelRatio || 2, 1.5), 2);
    const maxCanvasDim = 15800;
    const dpr = Math.max(1, Math.min(rawDpr, maxCanvasDim / Math.max(pageW, pageH)));

    const out = document.createElement('canvas');
    out.width = Math.round(pageW * dpr);
    out.height = Math.round(pageH * dpr);
    const ctx = out.getContext('2d');
    if (!ctx) return { exported: false, count: 0 };
    ctx.scale(dpr, dpr);
    ctx.textBaseline = 'middle';

    ctx.fillStyle = palette.pageBg;
    ctx.fillRect(0, 0, pageW, pageH);

    // 顶栏标题与导出时间
    const now = new Date();
    const headCy = outerPad + 13;
    ctx.fillStyle = palette.text;
    ctx.font = `600 15px ${FONT_SANS}`;
    ctx.textAlign = 'left';
    ctx.fillText(truncateText(ctx, title, cardW - 220), outerPad + 2, headCy);

    ctx.fillStyle = palette.muted;
    ctx.font = `500 11px ${FONT_MONO}`;
    ctx.textAlign = 'right';
    ctx.fillText(`HostMoon · ${formatStamp(now)}`, pageW - outerPad - 2, headCy);
    ctx.textAlign = 'left';

    let cursorY = outerPad + headerH;
    for (const m of cardMetrics) {
      const { card } = m;
      const cx = outerPad;
      const cy = cursorY;

      drawRoundedRect(ctx, cx, cy, cardW, m.h, 14);
      ctx.fillStyle = palette.cardBg;
      ctx.fill();
      ctx.lineWidth = 1;
      ctx.strokeStyle = palette.cardBorder;
      ctx.stroke();

      if (card.accentColor) {
        ctx.save();
        drawRoundedRect(ctx, cx, cy, cardW, m.h, 14);
        ctx.clip();
        ctx.fillStyle = card.accentColor;
        ctx.fillRect(cx, cy, 3.5, m.h);
        ctx.restore();
      }

      let iy = cy + cardPadY;
      const ix = cx + cardPadX;

      if (m.titleRowH > 0) {
        const tcy = iy + 11;
        if (card.dotColor) {
          ctx.beginPath();
          ctx.arc(ix + 4, tcy, 4, 0, Math.PI * 2);
          ctx.fillStyle = card.dotColor;
          ctx.fill();
        }
        if (m.header.title) {
          ctx.font = `600 13px ${FONT_SANS}`;
          ctx.fillStyle = palette.text;
          ctx.fillText(m.header.title, ix + (card.dotColor ? 14 : 0), tcy);
        }
        ctx.font = `500 10px ${FONT_MONO}`;
        for (const b of m.header.badges) {
          drawRoundedRect(ctx, ix + b.x, tcy + b.y - 9, b.w, 18, 6);
          if (b.bg && b.bg !== 'rgba(0, 0, 0, 0)' && b.bg !== 'transparent') {
            ctx.fillStyle = b.bg;
            ctx.fill();
          }
          ctx.strokeStyle = b.border;
          ctx.lineWidth = 1;
          ctx.stroke();
          ctx.fillStyle = b.color;
          ctx.fillText(b.text, ix + b.x + 7, tcy + b.y + 0.5);
        }
        iy += m.titleRowH;
      }

      if (m.summaryRowH > 0) {
        ctx.font = `500 11px ${FONT_MONO}`;
        ctx.fillStyle = palette.muted;
        ctx.fillText(truncateText(ctx, card.summaryText, innerW), ix, iy + 9);
        iy += m.summaryRowH;
      }

      if (m.legendRows.length > 0) {
        ctx.font = `500 11px ${FONT_SANS}`;
        for (const row of m.legendRows) {
          let lx = ix;
          const lcy = iy + 9;
          for (const item of row) {
            ctx.beginPath();
            ctx.arc(lx + 4, lcy, 3.5, 0, Math.PI * 2);
            ctx.fillStyle = item.color;
            ctx.fill();
            ctx.fillStyle = palette.text;
            ctx.fillText(item.label, lx + 12, lcy);
            lx += 14 + ctx.measureText(item.label).width + 14;
          }
          iy += 19;
        }
        iy += 4;
      }

      if (m.titleRowH || m.summaryRowH || m.legendH) {
        iy += 8;
      }

      if (card.canvases.length > 0) {
        const rendered = new Set<HTMLElement>();
        for (const layer of card.canvases) {
          const root = layer.el.closest<HTMLElement>('[data-hm-chart]');
          if (root && rendered.has(root)) continue;
          let image = layer.el;
          const pixelRatio = Math.min(3, dpr * m.scale);
          if (core && root && layer.el.width + 1 < layer.dw * pixelRatio) {
            try {
              const chart = core.echarts.getInstanceByDom(root);
              const highRes = chart?.renderToCanvas({ pixelRatio });
              if (highRes && highRes.width > layer.el.width && highRes.height > 0) {
                image = highRes;
                // renderToCanvas 已经合成这个实例的全部图层。
                rendered.add(root);
              }
            } catch {
              // 导出期间组件可能卸载，保留已获取的画布。
            }
          }
          ctx.drawImage(
            image,
            ix + layer.dx * m.scale,
            iy + layer.dy * m.scale,
            layer.dw * m.scale,
            layer.dh * m.scale,
          );
        }
      } else {
        ctx.font = `400 12px ${FONT_SANS}`;
        ctx.fillStyle = palette.muted;
        ctx.textAlign = 'center';
        ctx.fillText(card.emptyText, ix + innerW / 2, iy + m.drawPlotH / 2);
        ctx.textAlign = 'left';
      }
      iy += m.drawPlotH;

      // 直方图 10 列单行统计表
      if (card.table && card.table.rows.length > 0) {
        iy += 12;
        const headers = card.table.headers;
        const numColWidths = [92, 60, 62, 62, 62, 62, 62, 62, 72];
        const totalNumW = numColWidths.slice(0, Math.max(0, headers.length - 1)).reduce((a, b) => a + b, 0);
        const scaleCols = totalNumW > innerW * 0.7 ? (innerW * 0.7) / totalNumW : 1;
        const scaledNums = numColWidths.map((w) => Math.floor(w * scaleCols));
        const usedNumW = scaledNums.slice(0, Math.max(0, headers.length - 1)).reduce((a, b) => a + b, 0);
        const labelColW = Math.max(120, innerW - usedNumW);

        drawRoundedRect(ctx, ix, iy, innerW, 26, 7);
        ctx.fillStyle = palette.tableHeadBg;
        ctx.fill();

        ctx.font = `500 10.5px ${FONT_SANS}`;
        ctx.fillStyle = palette.muted;
        ctx.textAlign = 'left';
        ctx.fillText(headers[0] || '线路', ix + 10, iy + 13);
        let colRight = ix + labelColW;
        ctx.textAlign = 'right';
        for (let ci = 1; ci < headers.length; ci += 1) {
          colRight += scaledNums[ci - 1] ?? 62;
          ctx.fillText(headers[ci], colRight - 8, iy + 13);
        }
        iy += 28;

        for (let ri = 0; ri < card.table.rows.length; ri += 1) {
          const row = card.table.rows[ri];
          if (ri > 0) {
            ctx.fillStyle = palette.divider;
            ctx.fillRect(ix, iy, innerW, 1);
          }
          const rcy = iy + 14;
          let lx = ix + 10;
          if (row.dotColor) {
            ctx.beginPath();
            ctx.arc(lx + 3.5, rcy, 3.5, 0, Math.PI * 2);
            ctx.fillStyle = row.dotColor;
            ctx.fill();
            lx += 12;
          }
          ctx.font = `500 11px ${FONT_SANS}`;
          ctx.fillStyle = palette.text;
          ctx.textAlign = 'left';
          ctx.fillText(truncateText(ctx, row.cells[0] || '', labelColW - (lx - ix) - 8), lx, rcy);

          let rx = ix + labelColW;
          ctx.font = `500 11px ${FONT_MONO}`;
          ctx.textAlign = 'right';
          for (let ci = 1; ci < row.cells.length; ci += 1) {
            rx += scaledNums[ci - 1] ?? 62;
            if (ci === 2) {
              ctx.fillStyle = row.lossWarn ? palette.warn : palette.ok;
            } else if (ci === 5) {
              ctx.fillStyle = palette.accent;
            } else if (ci === 1 || ci === row.cells.length - 1) {
              ctx.fillStyle = palette.muted;
            } else {
              ctx.fillStyle = palette.text;
            }
            ctx.fillText(row.cells[ci] || '—', rx - 8, rcy);
          }
          iy += 28;
        }
        ctx.textAlign = 'left';
      }

      cursorY += m.h + cardGap;
    }

    if (hasSmokePing) {
      const fy = cursorY + 10;
      const isScatterOnly = cards.filter((c) => c.kind === 'smokeping').every((c) => c.mode === 'scatter');
      ctx.font = `400 10.5px ${FONT_SANS}`;
      ctx.fillStyle = palette.muted;
      ctx.textAlign = 'left';
      ctx.fillText(
        isScatterOnly ? '延迟散点（按丢包着色）' : 'Min~Max 波动烟雾 · Mean±σ 核心带 · Mean RTT（按丢包变色）',
        outerPad + 2,
        fy,
      );
      let rx = pageW - outerPad - 2;
      ctx.font = `500 10px ${FONT_MONO}`;
      for (let i = LOSS_LEGEND.length - 1; i >= 0; i -= 1) {
        const seg = LOSS_LEGEND[i];
        const tw = ctx.measureText(seg.label).width;
        ctx.fillStyle = palette.muted;
        ctx.textAlign = 'right';
        ctx.fillText(seg.label, rx, fy);
        rx -= tw + 11;
        drawRoundedRect(ctx, rx, fy - 4, 8, 8, 2);
        ctx.fillStyle = seg.color;
        ctx.fill();
        rx -= 8;
      }
      ctx.textAlign = 'left';
    }

    const filename = `${filenamePrefix}-${formatStamp(now, true)}.png`;
    await new Promise<void>((resolve, reject) => {
      out.toBlob(
        (blob) => {
          if (!blob) {
            try {
              const link = document.createElement('a');
              link.download = filename;
              link.href = out.toDataURL('image/png');
              link.click();
              resolve();
            } catch (err) {
              reject(err);
            }
            return;
          }
          const url = URL.createObjectURL(blob);
          const link = document.createElement('a');
          link.download = filename;
          link.href = url;
          document.body.appendChild(link);
          link.click();
          link.remove();
          window.setTimeout(() => URL.revokeObjectURL(url), 4000);
          resolve();
        },
        'image/png',
      );
    });

    return { exported: true, count: cards.length };
  } finally {
    for (const item of prevStyles) {
      item.node.style.contentVisibility = item.cv;
    }
  }
}
