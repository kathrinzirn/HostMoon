import entries from '../../../pkg/geo/china_cities.json' with { type: 'json' };

export type ChinaCity = { iata: string; name: string; city: string; province: string; lat: number; lon: number };
export const chinaCities: ChinaCity[] = entries;
const byCode = new Map(chinaCities.map((city) => [city.iata, city]));
const byName = [...chinaCities].sort((a, b) => b.name.length - a.name.length);

export function chinaCity(iata?: string): ChinaCity | undefined {
  return byCode.get(iata?.trim().toUpperCase() ?? '');
}

// Legacy targets may have only a display name. An explicit code wins over label inference.
export function chinaCityFromName(name?: string): ChinaCity | undefined {
  if (!name) return;
  for (const code of name.toUpperCase().match(/\b[A-Z]{3}\b/g) ?? []) {
    if (byCode.has(code)) return byCode.get(code);
  }
  return byName.find((city) => name.includes(city.name));
}
