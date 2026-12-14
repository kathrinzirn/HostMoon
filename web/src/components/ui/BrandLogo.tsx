interface BrandLogoProps {
  className?: string;
  title?: string;
}

/** 图形在 index.html 中内联一次，颜色直接继承当前区域，避免外部 SVG 错用系统主题。 */
export function BrandLogo({ className = 'w-8 h-8', title }: BrandLogoProps) {
  return (
    <svg width={64} height={64} viewBox="0 0 64 64" focusable="false"
      role={title ? 'img' : undefined} aria-hidden={title ? undefined : true}
      className={`hm-brand block shrink-0 select-none ${className}`}>
      {title && <title>{title}</title>}
      <use href="#hm-brand" />
    </svg>
  );
}
