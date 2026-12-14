import { Check, Copy, Plug } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { StatusPill } from '../../components/ui/GlassSurface';

interface Props {
  publicUrl?: string;
  issuedPlain: string;
  copied: string;
  handleCopy: (key: string, value: string, message: string) => void;
}

export function MCPClientConfig({ publicUrl, issuedPlain, copied, handleCopy }: Props) {
  const mcpPublicURL = (publicUrl || '').trim() || `${window.location.origin}/mcp`;
  const mcpSnippet = JSON.stringify(
    {
      mcpServers: {
        hostmoon: {
          transport: 'streamable-http',
          url: mcpPublicURL,
          headers: {
            Authorization: `Bearer ${issuedPlain || '<YOUR_HOSTMOON_SCOPED_TOKEN>'}`,
          },
        },
      },
    },
    null,
    2
  );

  return (
    <div id="hm-sec-mcp-snippet" className="scroll-mt-[calc(var(--hm-sticky-top)+60px)] relative hm-card p-4 md:p-5 space-y-3.5 text-xs min-w-0 max-w-full">
      <div className="flex flex-wrap items-center justify-between gap-2.5 min-w-0">
        <div className="flex items-center gap-2 min-w-0 shrink-0">
          <h3 className="font-semibold text-sm text-[var(--hm-text)] flex items-center gap-2 shrink-0 whitespace-nowrap">
            <Plug className="w-4 h-4 text-hm-violet shrink-0" /> 接入配置
          </h3>
          <StatusPill tone="info" className="font-mono !text-[10px] !px-2 !py-0.5 shrink-0">MCP</StatusPill>
        </div>
        <GlassButton
          size="sm"
          material="clear"
          iconPosition="start"
          icon={copied === 'mcp' ? <Check className="text-hm-ok" /> : <Copy />}
          onClick={() => handleCopy('mcp', mcpSnippet, 'MCP 配置 JSON 已复制')}
          className="shrink-0"
        >
          {copied === 'mcp' ? '已复制' : '复制 JSON'}
        </GlassButton>
      </div>

      <div className="hm-card-subtle px-3 py-2 flex items-center justify-between gap-2 min-w-0 max-w-full">
        <div className="min-w-0 flex-1">
          <div className="text-[10px] text-[var(--hm-muted)]">Streamable HTTP 端点</div>
          <div className="font-mono text-[11px] text-hm-accent truncate" title={mcpPublicURL}>{mcpPublicURL}</div>
        </div>
        <button
          type="button"
          onClick={() => handleCopy('mcp-url', mcpPublicURL, 'MCP 端点 URL 已复制')}
          className="hm-pill-btn h-7 px-3 text-[11px] shrink-0"
          title="复制端点 URL"
        >
          {copied === 'mcp-url' ? <Check className="w-3 h-3 text-hm-ok" /> : <Copy className="w-3 h-3" />}
          <span>{copied === 'mcp-url' ? '已复制' : '复制'}</span>
        </button>
      </div>

      <pre className="hm-terminal p-3.5 rounded-xl border font-mono text-[11px] min-w-0 max-w-full overflow-x-auto select-all leading-relaxed">{mcpSnippet}</pre>
    </div>
  );
}
