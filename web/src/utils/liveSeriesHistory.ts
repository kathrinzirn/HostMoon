// A rolling series endpoint may return a different subset of the same historical rounds on every poll.
export class LiveSeriesHistory<T extends { ts_ms: number }> {
  private entries = new Map<string, {
    range: string;
    fromMs: number;
    toMs: number;
    samples: T[];
    watermark: number;
    spacingMs: number;
  }>();

  retain(keys: Set<string>) {
    for (const key of this.entries.keys()) {
      if (!keys.has(key)) this.entries.delete(key);
    }
  }

  merge(key: string, range: string, fromMs: number, toMs: number, incoming: T[], limit: number): T[] {
    const prev = this.entries.get(key);
    const continuing = prev && prev.range === range && fromMs >= prev.fromMs &&
      toMs >= prev.toMs && fromMs <= prev.toMs;
    const samples = continuing ? prev.samples.filter(s => s.ts_ms >= fromMs) : [];
    let watermark = continuing ? prev.watermark : -Infinity;
    const spacingMs = continuing ? prev.spacingMs : Math.max(1, (toMs - fromMs) / limit);
    const sorted = incoming.filter(s => Number.isFinite(s.ts_ms) && s.ts_ms >= fromMs && s.ts_ms <= toMs)
      .sort((a, b) => a.ts_ms - b.ts_ms);
    for (const row of sorted) {
      if (row.ts_ms <= watermark) continue;
      watermark = row.ts_ms;
      // Keep the initial server sample intact. On dense long windows, admit new rounds
      // at the chart's time resolution without evicting or replacing visible points.
      if (samples.length >= limit && row.ts_ms - samples[samples.length - 1].ts_ms < spacingMs) continue;
      samples.push(row);
    }
    this.entries.set(key, { range, fromMs, toMs, samples, watermark, spacingMs });
    return samples;
  }
}
