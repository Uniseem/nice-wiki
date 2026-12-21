import { DrawerBody, DrawerHeader, DrawerHeaderTitle, OverlayDrawer, Button } from '@fluentui/react-components';
import { DismissRegular } from '@fluentui/react-icons';
import { DocTree, type TreeNode } from './doc-chrome';
import type { Translate } from './islands';

// 窄屏的文档树（按需加载）：Fluent OverlayDrawer 里放同一棵 Fluent Tree；点文档后收起。
export default function MobileNav({ open, onOpenChange, t, tree }: { open: boolean; onOpenChange: (open: boolean) => void; t: Translate; tree: TreeNode[] }) {
  return (
    <OverlayDrawer open={open} position="start" size="small" onOpenChange={(_, data) => onOpenChange(data.open)}>
      <DrawerHeader>
        <DrawerHeaderTitle action={<Button appearance="subtle" aria-label={t('关闭')} icon={<DismissRegular />} onClick={() => onOpenChange(false)} />}>
          {t('文档树')}
        </DrawerHeaderTitle>
      </DrawerHeader>
      <DrawerBody>
        <DocTree nodes={tree} t={t} onNavigate={() => window.setTimeout(() => onOpenChange(false), 0)} />
      </DrawerBody>
    </OverlayDrawer>
  );
}
