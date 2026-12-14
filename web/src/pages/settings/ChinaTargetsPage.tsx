import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ArrowRight,
  Check,
  ChevronRight,
  CircleHelp,
  GraduationCap,
  MapPin,
  Network,
  Orbit,
  Plus,
  RadioTower,
  RefreshCw,
  RotateCcw,
  Save,
  Search,
  Send,
  Trash2,
  X,
} from 'lucide-react';
import { apiFetch } from '../../api';
import { GlassButton } from '../../components/ui/GlassPrimitives';
import { ConfirmGlassDialog, notify } from '../../components/ui/GlassSurface';
import { SelectDropdown } from '../../components/SelectDropdown';
import { CitySkyline } from '../../components/network/ChinaSetupHint';
import { chinaCities, chinaCity } from '../../utils/chinaCities';
import {
  carriers,
  families,
  draftFromTargets,
  slotKey,
  validateChinaTargets,
  type TargetSettings,
  type TargetDraft,
  type DraftSlot,
} from '../../utils/chinaTargets';

const settingsURL = '/api/v1/settings/network-probe';
const carrierIcons = [RadioTower, Orbit, Network, GraduationCap];
const emptyDraft: TargetDraft = {};
interface Props {
  hosts: Array<{ id: string; name: string; kind: string; status: string; modules?: { net_probe?: boolean } }>;
  initialHostId?: string;
  onChange: (cfg: TargetSettings) => void;
  onAddHost: () => void;
}
type Confirmation = 'remove' | 'save' | 'apply' | 'reset';
const activeCities = (draft: TargetDraft) => [...new Set(Object.values(draft).map((t) => t.iata))];

function CityPicker({
  current,
  onChoose,
  onClose,
}: {
  current: string[];
  onChoose: (codes: string[]) => void;
  onClose?: () => void;
}) {
  const [query, setQuery] = useState('');
  const [selection, setSelection] = useState<string[]>([]);
  const listRef = useRef<HTMLDivElement>(null);
  const matches = useMemo(() => {
    const search = query.trim().toLowerCase();
    return chinaCities.filter((c) =>
      [c.name, c.iata, c.city, c.province].some((v) => v.toLowerCase().includes(search)),
    );
  }, [query]);
  return (
    <div className="hm-card ct-picker">
      <div className="ct-row">
        <div className="ct-title">
          <MapPin size={17} />
          选择城市 <small>共 {chinaCities.length} 个</small>
        </div>
        <label className="ct-search">
          <Search size={15} />
          <input
            type="search"
            placeholder="搜索城市、省份或 IATA"
            aria-label="搜索城市、省份或 IATA"
            value={query}
            onChange={(e) => {
              setQuery(e.target.value);
              if (listRef.current) listRef.current.scrollTop = 0;
            }}
          />
        </label>
      </div>
      {selection.length > 0 && (
        <div className="ct-tags">
          {selection.map((code) => (
            <button type="button" key={code} onClick={() => setSelection(selection.filter((v) => v !== code))}>
              {chinaCity(code)?.name} <X size={12} />
            </button>
          ))}
        </div>
      )}
      <div className="ct-grid" ref={listRef}>
        {matches.map(({ iata, name, province }) => {
          const added = current.includes(iata);
          const checked = selection.includes(iata) || added;
          return (
            <button
              key={iata}
              type="button"
              title={province + ' · ' + name + ' ' + iata}
              aria-pressed={checked}
              disabled={added}
              onClick={() => setSelection(checked ? selection.filter((v) => v !== iata) : [...selection, iata])}
            >
              <span className="ct-checkbox">{checked && <Check size={12} strokeWidth={3} />}</span>
              <span className="truncate">{name}</span>
              <code>{iata}</code>
            </button>
          );
        })}
        {!matches.length && (
          <p className="col-span-full text-center text-[var(--hm-muted)] py-9">
            未找到城市，请尝试其他名称或三字码。
          </p>
        )}
      </div>
      <div className="ct-row ct-footer">
        <span>
          已选 <strong>{selection.length}</strong> 个城市
        </span>
        <div className="flex items-center gap-2">
          {onClose && <GlassButton onClick={onClose}>取消</GlassButton>}
          <GlassButton
            disabled={!selection.length}
            onClick={() => onChoose(selection)}
            icon={<ArrowRight />}
            material="tinted"
            className="hm-primary"
          >
            填写目标
          </GlassButton>
        </div>
      </div>
    </div>
  );
}

export default function ChinaTargetsPage({ hosts, initialHostId, onChange, onAddHost }: Props) {
  const [saved, setSaved] = useState<TargetDraft>(emptyDraft);
  const [draft, setDraft] = useState<TargetDraft>(emptyDraft);
  const [loaded, setLoaded] = useState(false);
  const [configured, setConfigured] = useState(false);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [confirm, setConfirm] = useState<Confirmation>();
  const [codes, setCodes] = useState<string[]>([]);
  const [city, setCity] = useState('');
  const [picking, setPicking] = useState(false);
  const [help, setHelp] = useState(false);
  const [hostId, setHostId] = useState(initialHostId ?? '');
  const [applied, setApplied] = useState('');
  const [validate, setValidate] = useState(false);
  const tabList = useRef<HTMLDivElement>(null);
  const { targets, errors } = useMemo(() => validateChinaTargets(draft), [draft]);
  const dirty = JSON.stringify(draft) !== JSON.stringify(saved);
  const savedCount = Object.keys(saved).length;
  const eligible = hosts.filter((h) => h.kind === 'agent' && h.status !== 'retired' && h.modules?.net_probe);
  const selected = eligible.find((h) => h.id === hostId);
  const current = chinaCity(city);
  const removed = Object.keys(saved).filter(
    (k) => !draft[k] || (!draft[k].address.trim() && !draft[k].port.trim()),
  ).length;
  const invalidCities = new Set(Object.keys(errors).map((key) => draft[key].iata));

  const reset = useCallback((next: TargetDraft, focus?: string) => {
    const cities = activeCities(next);
    setCodes(cities);
    setCity(focus && cities.includes(focus) ? focus : (cities[0] ?? ''));
    setDraft(next);
    setPicking(false);
    setValidate(false);
    setError('');
  }, []);
  const accept = useCallback(
    (cfg: TargetSettings, focus?: string) => {
      if (!Array.isArray(cfg.china_isp_targets)) throw new Error('需要全局管理员权限才能编辑四网目标。');
      const next = draftFromTargets(cfg.china_isp_targets);
      setSaved(next);
      setConfigured(Boolean(cfg.china_isp_configured));
      reset(next, focus);
      onChange(cfg);
      setLoaded(true);
      setApplied('');
    },
    [onChange, reset],
  );

  const load = useCallback(
    async (signal?: AbortSignal) => {
      setError('');
      try {
        const cfg = await apiFetch<TargetSettings>(settingsURL, { cache: 'no-store', signal });
        if (!signal?.aborted) accept(cfg);
      } catch (e: any) {
        if (!signal?.aborted) setError(e.message || '读取目标失败');
      }
    },
    [accept],
  );
  useEffect(() => {
    const controller = new AbortController();
    void load(controller.signal);
    return () => controller.abort();
  }, [load]);
  useEffect(() => {
    const tabs = tabList.current;
    const active = tabs?.querySelector<HTMLElement>('[aria-pressed=true]');
    if (tabs && active) tabs.scrollLeft = active.offsetLeft - (tabs.clientWidth - active.offsetWidth) / 2;
  }, [city, picking]);
  useEffect(() => {
    if (!dirty) return;
    const warn = (e: BeforeUnloadEvent) => e.preventDefault();
    window.addEventListener('beforeunload', warn);
    return () => window.removeEventListener('beforeunload', warn);
  }, [dirty]);

  function edit(slot: DraftSlot) {
    const key = slotKey(slot.iata, slot.isp, slot.family);
    setDraft((prev) => {
      const next = { ...prev };
      if (slot.address || slot.port) next[key] = slot;
      else delete next[key];
      return next;
    });
    setApplied('');
    setError('');
  }

  async function save() {
    setValidate(true);
    const invalid = Object.keys(errors)[0];
    if (invalid) {
      setCity(draft[invalid].iata);
      setError('请检查标出的地址和端口。未使用的线路请将两项都留空。');
      return;
    }
    if (removed && confirm !== 'save') {
      setConfirm('save');
      return;
    }
    setBusy(true);
    setError('');
    try {
      const cfg = await apiFetch<TargetSettings>(settingsURL, {
        method: 'PUT',
        body: JSON.stringify({ china_isp_targets: targets }),
      });
      accept(cfg, city);
      notify.success('四网目标已保存', '选择观测节点后应用配置。');
    } catch (e: any) {
      setError(e.message || '保存失败，请重试');
    } finally {
      setBusy(false);
    }
  }

  async function apply() {
    if (!selected || dirty || busy) return;
    setError('');
    setApplied('');
    setBusy(true);
    try {
      const res = await apiFetch<{ added: number; updated: number; removed: number }>(
        '/api/v1/network/china-isp/' + encodeURIComponent(selected.id),
        { method: 'POST' },
      );
      const result = `新增 ${res.added} · 更新 ${res.updated} · 移除 ${res.removed}`;
      setApplied(result);
      notify.success(`已应用到 ${selected.name}`, result);
    } catch (e: any) {
      setError(e.message || '应用失败，请重试');
    } finally {
      setBusy(false);
    }
  }

  function removeCity() {
    setDraft(Object.fromEntries(Object.entries(draft).filter(([, s]) => s.iata !== city)));
    const remaining = codes.filter((c) => c !== city);
    setCodes(remaining);
    setCity(remaining[0] ?? '');
    setApplied('');
    setError('');
  }

  const actions = {
    remove: {
      title: `移除${current?.name}？`,
      text: '移除这个城市的所有地址和端口。保存并应用到节点后生效。',
      button: '移除城市',
      run: removeCity,
    },
    reset: {
      title: '放弃未保存的更改？',
      text: '恢复上次保存的四网目标。',
      button: '放弃更改',
      run: () => reset(saved, city),
    },
    save: {
      title: targets.length ? '确认移除线路？' : '清空四网目标？',
      text: `将移除 ${removed} 个目标。已下发的线路在重新应用后才会移除。`,
      button: '确认保存',
      run: save,
    },
    apply: {
      title: `应用到${selected?.name}？`,
      text: `将同步 ${savedCount} 个目标，移除该节点上已从模板删除的线路。手工添加的目标不受影响。`,
      button: '确认应用',
      run: apply,
    },
  };

  if (!loaded)
    return (
      <div className="hm-card p-6 text-sm">
        {error ? (
          <div role="alert">
            {error} <GlassButton onClick={() => load()}>重试</GlassButton>
          </div>
        ) : (
          '正在读取四网目标…'
        )}
      </div>
    );
  const step = picking || (!codes.length && !dirty) ? 0 : dirty || !configured ? 1 : 2;
  return (
    <section className="ct-page" aria-label="四网探测目标">
      <header className="ct-hero hm-card">
        <CitySkyline />
        <h2>中国四网探测</h2>
        <p>自定义电信、联通、移动和教育网的探测线路。只需填写要监测的目标。</p>
        <ol>
          {['选择城市', '填写地址与端口', '应用到节点'].map((label, i) => (
            <li key={label} className={i <= step ? 'is-active' : ''}>
              {i > 0 && <ChevronRight size={14} />}
              <b>{i < step ? <Check size={12} /> : i + 1}</b>
              {label}
            </li>
          ))}
        </ol>
      </header>
      {picking || (!codes.length && !dirty) ? (
        <CityPicker
          current={codes}
          onClose={codes.length || dirty ? () => setPicking(false) : undefined}
          onChoose={(next) => {
            setCodes([...codes, ...next]);
            setCity(next[0]);
            setPicking(false);
          }}
        />
      ) : (
        <div className="hm-card ct-editor">
          <div className="ct-row">
            <div className="ct-title">
              <MapPin size={17} />
              {codes.length} 个城市<small>{targets.length} 个目标</small>
            </div>
            <GlassButton
              size="sm"
              icon={<Plus />}
              iconPosition="start"
              onClick={() => setPicking(true)}
              disabled={busy}
            >
              添加城市
            </GlassButton>
          </div>
          {!!codes.length && (
            <div className="ct-tabs hm-scroll-x" ref={tabList}>
              {codes.map((code) => (
                <button
                  key={code}
                  type="button"
                  aria-label={chinaCity(code)?.name + ' ' + code}
                  aria-pressed={city === code}
                  onClick={() => setCity(code)}
                  data-error={validate && invalidCities.has(code)}
                >
                  {chinaCity(code)?.name} <code>{code}</code>
                </button>
              ))}
            </div>
          )}
          {current ? (
            <>
              <div className="ct-row ct-field-title">
                <span>
                  <b>{current.name}</b> <code>{current.iata}</code>
                </span>
                <div className="flex items-center gap-4">
                  <button type="button" onClick={() => setHelp(!help)} aria-expanded={help}>
                    <CircleHelp size={14} />
                    填写说明
                  </button>
                  <button type="button" disabled={busy} onClick={() => setConfirm('remove')}>
                    <Trash2 size={14} />
                    移除城市
                  </button>
                </div>
              </div>
              {help && (
                <div className="ct-note">
                  每条线路需填写域名或对应版本的 IP，并指定 TCP
                  端口（1–65535）。同一地址族内地址不能重复。两项都留空表示未提供，矩阵中不绘制该线路。
                </div>
              )}
              <div className="ct-matrix">
                <div className="ct-line ct-head">
                  <span>运营商</span>
                  <span>IPv4 地址 / 域名</span>
                  <span>IPv6 地址 / 域名</span>
                </div>
                {carriers.map((isp, i) => {
                  const Icon = carrierIcons[i];
                  return (
                    <div className="ct-line" key={isp}>
                      <div className="ct-carrier">
                        <i>
                          <Icon size={16} />
                        </i>
                        {isp}
                      </div>
                      {families.map((family) => {
                        const key = slotKey(city, isp, family);
                        const slot = draft[key] ?? { iata: city, isp, family, address: '', port: '' };
                        const label = family === 'ipv4' ? 'IPv4' : 'IPv6';
                        const title = current.name + isp + label;
                        const invalid = validate && errors[key];
                        return (
                          <div className="ct-inputs" key={key}>
                            <span>{label}</span>
                            <div
                              className="ct-pair"
                              data-invalid={!!invalid}
                              data-filled={!!slot.address && !!slot.port && !errors[key]}
                            >
                              <input
                                aria-label={title + '地址'}
                                value={slot.address}
                                placeholder={'域名或 ' + label}
                                autoComplete="off"
                                spellCheck={false}
                                autoCapitalize="none"
                                disabled={busy}
                                aria-invalid={!!invalid}
                                onChange={(e) => edit({ ...slot, address: e.target.value })}
                              />
                              <input
                                aria-label={title + '端口'}
                                value={slot.port}
                                placeholder="端口"
                                inputMode="numeric"
                                autoComplete="off"
                                disabled={busy}
                                aria-invalid={!!invalid}
                                onChange={(e) => edit({ ...slot, port: e.target.value })}
                              />
                              <button
                                type="button"
                                title="清空此线路"
                                aria-label={'清空' + title}
                                disabled={busy || !draft[key]}
                                onClick={() => edit({ ...slot, address: '', port: '' })}
                              >
                                <X size={13} />
                              </button>
                            </div>
                            {invalid && <small role="alert">{invalid}</small>}
                          </div>
                        );
                      })}
                    </div>
                  );
                })}
              </div>
            </>
          ) : (
            <div className="ct-note">已移除所有城市。保存后可将空配置应用到指定节点。</div>
          )}
          <div className="ct-row ct-footer">
            <span>
              {dirty ? '有未保存的更改' : savedCount ? '已保存 · 重新应用后生效' : '空白线路不会参与探测'}
            </span>
            <div className="flex items-center gap-2">
              {dirty && (
                <GlassButton disabled={busy} icon={<RotateCcw />} onClick={() => setConfirm('reset')}>
                  撤销
                </GlassButton>
              )}
              <GlassButton
                material="tinted"
                className="hm-primary"
                disabled={!dirty || busy}
                icon={<Save />}
                iconPosition="start"
                onClick={save}
              >
                保存目标
              </GlassButton>
            </div>
          </div>
        </div>
      )}
      {error && (
        <div role="alert" className="ct-note text-hm-error">
          {error}
        </div>
      )}
      {!picking && (configured || dirty || codes.length > 0) && (
        <div className="hm-card ct-row ct-apply">
          <div>
            <div className="ct-title">
              <Send size={16} />
              应用到节点
            </div>
            <p>
              {applied ||
                (dirty
                  ? '请先保存目标'
                  : savedCount
                    ? `将已保存的 ${savedCount} 个目标同步到观测节点`
                    : configured
                      ? '同步空配置将移除该节点上由模板管理的目标'
                      : '保存后即可应用到观测节点')}
            </p>
          </div>
          {eligible.length > 0 ? (
            <div className="ct-apply-controls">
              <SelectDropdown
                title="选择观测节点"
                value={selected?.id ?? ''}
                size="md"
                placeholder="选择观测节点"
                onChange={(id) => {
                  setHostId(id);
                  setApplied('');
                }}
                disabled={busy}
                options={eligible.map((h) => ({ value: h.id, label: h.name }))}
              />
              <GlassButton
                icon={<RefreshCw />}
                iconPosition="start"
                className={selected && configured && !dirty ? 'hm-primary' : ''}
                material={selected && configured && !dirty ? 'tinted' : 'clear'}
                disabled={busy || dirty || !configured || !selected}
                onClick={() => setConfirm('apply')}
              >
                应用
              </GlassButton>
            </div>
          ) : (
            <GlassButton onClick={onAddHost} icon={<Plus />} iconPosition="start">
              接入节点
            </GlassButton>
          )}
        </div>
      )}
      {confirm && (
        <ConfirmGlassDialog
          open
          onOpenChange={(open) => {
            if (!open) setConfirm(undefined);
          }}
          title={actions[confirm].title}
          description={actions[confirm].text}
          confirmLabel={actions[confirm].button}
          confirmVariant={confirm === 'apply' && savedCount ? 'solid' : 'destructive'}
          onConfirm={actions[confirm].run}
        />
      )}
    </section>
  );
}
