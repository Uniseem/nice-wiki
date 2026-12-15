import { DialogHeader, Drawer, VStack } from '@ui/kit';
import type { Translate } from './islands';

// 窄屏的文档树（按需加载）：复用服务端已经输出的导航（同一份 HTML），放进左侧抽屉。
// 每次渲染都重新取，站内换页后当前项跟着变。
export default function MobileNav({ open, onOpenChange, t }: { open: boolean; onOpenChange: (open: boolean) => void; t: Translate }) {
  const html = document.getElementById('nw-tree')?.innerHTML ?? '';
  if (!html) return null;
  return (
    <Drawer isOpen={open} label={t('文档树')} padding={0} side="start" width={320} onOpenChange={onOpenChange}>
      <VStack className="h-full">
        <DialogHeader className="px-4 pt-4" title={t('文档树')} onOpenChange={onOpenChange} />
        <nav
          aria-label={t('文档树')}
          className="nw-tree flex-1 overflow-y-auto px-3 pb-6 pt-2 text-sm"
          dangerouslySetInnerHTML={{ __html: html }}
          onClick={(event) => {
            if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
            const link = (event.target as Element | null)?.closest('a[href]') as HTMLAnchorElement | null;
            if (!link) return;
            try {
              const url = new URL(link.href, location.href);
              if (url.origin === location.origin && url.pathname + url.search === location.pathname + location.search) {
                event.preventDefault();
                onOpenChange(false);
                return;
              }
            } catch { /* 交给浏览器 */ }
            window.setTimeout(() => onOpenChange(false), 0);
          }}
        />
      </VStack>
    </Drawer>
  );
}
