import { makeStyles, mergeClasses, tokens } from '@fluentui/react-components';

const useRowStyles = makeStyles({
  row: {
    justifyContent: 'flex-start', textAlign: 'start', fontWeight: tokens.fontWeightRegular, minWidth: 0, maxWidth: 'none', height: 'auto',
    paddingInline: tokens.spacingHorizontalS, borderRadius: 'var(--nw-radius-control)', color: 'inherit',
  },
  bare: { paddingInline: 0 },
});

// 列表行、菜单项一类整行可点的按钮：Fluent Button 默认居中加粗，这里改成左对齐、常规字重。
export function useRowButtonClass(bare = false) {
  const styles = useRowStyles();
  return mergeClasses(styles.row, bare && styles.bare);
}
