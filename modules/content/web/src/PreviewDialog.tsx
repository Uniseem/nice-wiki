import { Button } from '@astryxdesign/core/Button';
import { Dialog } from '@astryxdesign/core/Dialog';
import { Icon } from '@astryxdesign/core/Icon';
import { SegmentedControl, SegmentedControlItem } from '@astryxdesign/core/SegmentedControl';
import { ArrowUpRightFromSquare, Display, Eye, Smartphone } from '@gravity-ui/icons';
import { cn, t } from '@ui';
import { useState } from 'react';

// 草稿预览：在后台里用全屏对话框嵌入预览页（同源），不弹新窗口，也就不受浏览器弹窗拦截影响；
// 可切换桌面/手机宽度，需要时用普通链接在新标签页打开。
export function PreviewDialog({ url, title, onClose }: { url: string; title: string; onClose: () => void }) {
  const [width, setWidth] = useState<'desktop' | 'mobile'>('desktop');
  return (
    <Dialog isOpen maxHeight="100dvh" padding={0} width="100vw" onOpenChange={(open) => { if (!open) onClose(); }}>
      <div className="flex h-dvh max-h-dvh flex-col">
        <div className="flex shrink-0 flex-wrap items-center gap-3 border-b border-separator px-4 py-2.5">
          <Eye className="size-4 text-muted" />
          <strong className="min-w-0 truncate text-sm font-semibold">{t('草稿预览：{0}', title)}</strong>
          <span className="hidden text-xs text-muted md:inline">{t('访客看不到这个预览，发布后才会公开。')}</span>
          <span className="flex-1" />
          <SegmentedControl label={t('预览宽度')} size="sm" value={width} onChange={(next) => setWidth(next as 'desktop' | 'mobile')}>
            <SegmentedControlItem icon={<Icon icon={Display} />} isLabelHidden label={t('桌面宽度')} value="desktop" />
            <SegmentedControlItem icon={<Icon icon={Smartphone} />} isLabelHidden label={t('手机宽度')} value="mobile" />
          </SegmentedControl>
          <Button href={url} icon={<Icon icon={ArrowUpRightFromSquare} />} label={t('在新标签页打开')} size="sm" target="_blank" variant="ghost" />
          <Button label={t('关闭')} size="sm" variant="primary" onClick={onClose} />
        </div>
        <div className="flex min-h-0 flex-1 justify-center overflow-auto bg-surface-secondary">
          <iframe className={cn('h-full border-0 bg-background', width === 'mobile' ? 'my-4 h-[calc(100%-2rem)] w-[390px] rounded-2xl shadow-overlay' : 'w-full')} src={url} title={t('草稿预览')} />
        </div>
      </div>
    </Dialog>
  );
}
