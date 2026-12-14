import { useLayoutEffect, useRef } from 'react';
import {
  Bell, Ellipsis, Eye, LayoutDashboard, LogOut, PanelLeftClose,
  PanelLeftOpen, Settings, type LucideIcon,
  // hm:if network
  Globe,
  // hm:end
} from 'lucide-react';
import { BrandLogo } from './ui/BrandLogo';
import { useHasFullscreenOverlay } from './ui/Sheet';
import { useMediaQuery } from '../hooks/useMediaQuery';
import { useVisualViewport } from '../hooks/useVisualViewport';

const alerts = {
  section: '告警与设置', label: '告警通知', shortLabel: '告警',
  keywords: ['alert', 'incident', 'notification', 'webhook', 'telegram'],
};

const settingsKeywords = ['settings', 'token', 'passkey', 'theme', 'public'];
// hm:if mcp
settingsKeywords.push('mcp');
// hm:end
// hm:if network
settingsKeywords.push('sensitivity', '四网目标', '探测目标');
// hm:end

// 桌面、移动端、全局搜索、恢复上次页面统一使用同一份注册表。
const groups = [
  { label: '观测', items: [
    { id: 'overview', label: '节点总览', shortLabel: '总览', icon: LayoutDashboard, keywords: ['host', 'nodes', 'dashboard', 'fleet'] },
    // hm:if network
    { id: 'network', label: '全球网络', shortLabel: '网络', icon: Globe, keywords: ['ping', 'tls', 'isp', 'relay', 'latency'] },
    // hm:end
  ] },
  { label: '资产与运维', items: [
  ] },
  { label: alerts.section, items: [
    { id: 'alerts', label: alerts.label, shortLabel: alerts.shortLabel, icon: Bell, keywords: alerts.keywords },
    { id: 'settings', label: '系统设置', shortLabel: '设置', icon: Settings, keywords: settingsKeywords },
  ] },
] as const;

export type NavKey = (typeof groups)[number]['items'][number]['id'];

interface NavItem {
  id: NavKey;
  label: string;
  shortLabel: string;
  icon: LucideIcon;
  keywords: readonly string[];
}

export const navItems = groups.flatMap<NavItem>(group => group.items);
export const navById = Object.fromEntries(navItems.map(item => [item.id, item])) as Record<NavKey, NavItem>;
export const moreItems = [
  navById.settings,
];
const mobileItems = navItems.filter(item => !moreItems.includes(item));

function AlertCount({ count }: { count: number }) {
  return count > 0 ? <span className="hm-alert-count">{count > 99 ? '99+' : count}</span> : null;
}

interface NavProps {
  current: NavKey;
  firingAlerts: number;
  onSelectNav: (target: NavKey) => void;
}

interface NavigationRailProps extends NavProps {
  collapsed: boolean;
  toggle: () => void;
  online: number;
  total: number;
  actor: string;
  displayName: string;
  openPublic: () => void;
  logout: () => void;
}

/** 侧栏与平板窄栏共用同一组导航节点，切换宽度时保留焦点。 */
export function NavigationRail({
  current, collapsed, toggle, online, total, firingAlerts, actor, displayName,
  onSelectNav, openPublic, logout,
}: NavigationRailProps) {
  const tablet = useMediaQuery('(max-width: 1023px)');
  const markerRef = useRef<HTMLSpanElement>(null);
  const previousItem = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const marker = markerRef.current;
    const currentItem = marker?.parentElement;
    const previous = previousItem.current;
    previousItem.current = currentItem ?? null;
    if (!marker || !currentItem || !previous || previous === currentItem ||
        !marker.animate || window.matchMedia('(prefers-reduced-motion: reduce)').matches) return;
    // 只在切页时读取两个位置。标记归属当前按钮，折叠、滚动和缩放后无需监听尺寸。
    const dy = previous.offsetTop - currentItem.offsetTop;
    if (!dy) return;
    const move = marker.animate(
      [{ transform: `translateY(${dy}px)`, opacity: .65 }, { transform: 'translateY(0)', opacity: 1 }],
      { duration: Math.min(260, 155 + Math.abs(dy) * .3), easing: 'cubic-bezier(.22,1,.36,1)' }
    );
    return () => move.cancel();
  }, [current]);
  const toggleLabel = collapsed ? '展开侧边栏' : '收起侧边栏';
  const RailIcon = collapsed ? PanelLeftOpen : PanelLeftClose;
  const hint = collapsed && !tablet;
  return (
    <aside className="hm-rail hidden md:flex" data-compact={tablet || collapsed || undefined}>
      <div className="hm-rail-brand">
        <button className="hm-wordmark" type="button" onClick={() => onSelectNav('overview')}
          aria-label="HostMoon 节点总览" title="HostMoon 节点总览">
          <BrandLogo className="size-9" />
          <span className="hm-rail-wide">HostMoon</span>
        </button>
      </div>
      <button type="button" className="hm-rail-link hm-rail-toggle" onClick={toggle}
        title={hint ? undefined : toggleLabel + ' (⌘\\)'} aria-label={toggleLabel} aria-expanded={!collapsed}>
        <RailIcon className="size-[18px]" />
        <span className="hm-rail-wide">收起侧边栏</span>
        <kbd className="hm-rail-wide hm-rail-key">⌘\</kbd>
      </button>
      <nav aria-label="主导航" className="hm-rail-sections hm-no-scrollbar">
        {groups.filter(group => group.items.length > 0).map(group => (
          <div key={group.label} className="hm-rail-section">
            <div className="hm-rail-caption"><span className="hm-rail-wide">{group.label}</span></div>
            {group.items.map(item => (
              <button key={item.id} type="button" onClick={() => onSelectNav(item.id)}
                className="hm-rail-link" title={hint ? undefined : item.label} aria-label={item.label}
                aria-current={current === item.id ? 'page' : undefined}>
                {current === item.id && <span ref={markerRef} className="hm-rail-marker" aria-hidden="true" />}
                <item.icon className="size-[18px] shrink-0" strokeWidth={1.8} />
                <span className="hm-rail-wide">{item.label}</span>
                <span className="hm-rail-short">{item.shortLabel}</span>
                {item.id === 'overview' && total > 0 && (
                  <span className="hm-rail-wide hm-rail-total tabular-nums">
                    <span className={online === total ? 'text-[#72dfc6]' : 'text-[#ffca72]'}>{online}</span>/{total}
                  </span>
                )}
                {item.id === 'alerts' && <AlertCount count={firingAlerts} />}
              </button>
            ))}
          </div>
        ))}
      </nav>

      <div className="hm-rail-footer">
        <button type="button" onClick={openPublic} className="hm-rail-link"
          aria-label="游客只读视图" title={hint ? undefined : '游客只读视图'}>
          <Eye className="size-[18px]" strokeWidth={1.8} />
          <span className="hm-rail-wide">游客只读视图</span>
        </button>
        <button type="button" onClick={logout} className="hm-rail-link hm-rail-logout"
          aria-label="退出登录" title={hint ? undefined : `退出登录 (${displayName})`}>
          <LogOut className="size-[18px]" />
          <span className="hm-rail-wide">退出登录</span>
          <span className="hm-rail-wide hm-rail-actor" title={actor}>{displayName}</span>
        </button>
      </div>
    </aside>
  );
}

interface MobileTabBarProps extends NavProps {
  showMoreSheet: boolean;
  onOpenMore: () => void;
}

/** 键盘或全屏浮层占用屏幕时不遮挡内容。 */
export function MobileTabBar({ current, firingAlerts, onSelectNav, showMoreSheet, onOpenMore }: MobileTabBarProps) {
  const vv = useVisualViewport();
  const hasFullscreenOverlay = useHasFullscreenOverlay();
  if (vv.keyboardOpen || hasFullscreenOverlay) return null;

  const active = showMoreSheet || moreItems.some(item => item.id === current) ? 'more' : current;
  const tabs = [...mobileItems, { id: 'more' as const, shortLabel: '更多', icon: Ellipsis }];
  const index = tabs.findIndex(item => item.id === active);
  return (
    <div className="hm-dock-wrap md:hidden">
      <nav className="hm-dock" style={{ '--hm-tab-count': tabs.length } as React.CSSProperties} role="tablist" aria-label="主导航">
        <span className="hm-dock-indicator" aria-hidden="true" style={{ transform: `translateX(${index * 100}%)` }} />
        {tabs.map(({ id, shortLabel, icon: Icon }) => (
          <button key={id} type="button" className="hm-dock-tab" role="tab"
            aria-selected={active === id} onClick={id === 'more' ? onOpenMore : () => onSelectNav(id)}>
            <Icon className="size-5" strokeWidth={active === id ? 2.2 : 1.8} />
            {shortLabel}
            {id === 'alerts' && <AlertCount count={firingAlerts} />}
          </button>
        ))}
      </nav>
    </div>
  );
}
