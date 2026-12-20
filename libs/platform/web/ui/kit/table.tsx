import { createContext, useContext, type HTMLAttributes, type ReactNode, type TdHTMLAttributes, type ThHTMLAttributes } from 'react';
import { cn } from '../dom';
import { kt as t } from './strings';
import { CheckboxInput } from './form';

export type TableColumn<T> = { key: string; header: ReactNode; align?: 'start' | 'end' | 'center'; width?: string; renderCell: (row: T) => ReactNode };
export type TableSelection<T> = { selected: Set<string>; onChange: (next: Set<string>) => void; getRowLabel?: (row: T) => string };

const HoverContext = createContext(false);
const alignClass = { start: 'text-start', end: 'text-end', center: 'text-center' } as const;

// 表格：传 data 和 columns 时自动生成；否则按 TableHeader/TableBody/TableRow/TableCell 自己组合。
export function Table<T>({ 'aria-label': label, data, columns, idKey, emptyState, hasHover = false, selection, className, children }: {
  'aria-label'?: string; data?: T[]; columns?: TableColumn<T>[]; idKey?: keyof T | ((row: T) => string); emptyState?: ReactNode | false;
  hasHover?: boolean; selection?: TableSelection<T>; className?: string; children?: ReactNode;
}) {
  const table = (body: ReactNode) => (
    <HoverContext.Provider value={hasHover}>
      <div className={cn('min-w-0 overflow-x-auto', className)}>
        <table aria-label={label} className="w-full border-collapse text-sm">{body}</table>
      </div>
    </HoverContext.Provider>
  );
  if (!data || !columns) return table(children);
  const idOf = (row: T) => String(typeof idKey === 'function' ? idKey(row) : row[idKey as keyof T]);
  const allSelected = !!selection && data.length > 0 && data.every((row) => selection.selected.has(idOf(row)));
  const someSelected = !!selection && data.some((row) => selection.selected.has(idOf(row)));
  if (!data.length && emptyState !== false && emptyState !== undefined) {
    return <>
      {table(<thead><tr className="border-b border-separator">{columns.map((column) => <th key={column.key} scope="col" className={headerCellClass(column.align)}>{column.header}</th>)}</tr></thead>)}
      <div className="py-2">{emptyState}</div>
    </>;
  }
  return table(<>
    <thead>
      <tr className="border-b border-separator">
        {selection && (
          <th scope="col" className="w-8 px-2 py-2">
            <CheckboxInput label={t('全选')} isLabelHidden value={allSelected} onChange={(on) => {
              const next = new Set(selection.selected);
              for (const row of data) on ? next.add(idOf(row)) : next.delete(idOf(row));
              selection.onChange(next);
            }} className={someSelected && !allSelected ? 'opacity-70' : undefined} />
          </th>
        )}
        {columns.map((column) => <th key={column.key} scope="col" className={headerCellClass(column.align)} style={column.width ? { width: column.width } : undefined}>{column.header}</th>)}
      </tr>
    </thead>
    <tbody>
      {data.map((row) => {
        const id = idOf(row);
        return (
          <TableRow key={id} aria-selected={selection ? selection.selected.has(id) : undefined}>
            {selection && (
              <td className="w-8 px-2 py-2.5 align-middle">
                <CheckboxInput label={selection.getRowLabel?.(row) ?? id} isLabelHidden value={selection.selected.has(id)} onChange={(on) => {
                  const next = new Set(selection.selected);
                  on ? next.add(id) : next.delete(id);
                  selection.onChange(next);
                }} />
              </td>
            )}
            {columns.map((column) => <TableCell key={column.key} className={alignClass[column.align ?? 'start']}>{column.renderCell(row)}</TableCell>)}
          </TableRow>
        );
      })}
    </tbody>
  </>);
}

function headerCellClass(align: 'start' | 'end' | 'center' = 'start') {
  return cn('h-11 whitespace-nowrap px-3 text-sm font-semibold text-foreground first:ps-3 last:pe-3', alignClass[align]);
}

export function TableHeader({ children }: { children?: ReactNode }) {
  return <thead className="[&>tr]:border-b [&>tr]:border-separator">{children}</thead>;
}

export function TableBody({ children }: { children?: ReactNode }) {
  return <tbody>{children}</tbody>;
}

export function TableRow({ className, ...rest }: HTMLAttributes<HTMLTableRowElement>) {
  const hover = useContext(HoverContext);
  return <tr {...rest} className={cn('border-b border-separator last:border-b-0 [thead_&]:last:border-b', hover && '[tbody_&]:hover:bg-surface-secondary', 'aria-selected:bg-surface-tertiary', className)} />;
}

export function TableHeaderCell({ className, ...rest }: ThHTMLAttributes<HTMLTableCellElement>) {
  return <th scope="col" {...rest} className={cn(headerCellClass(), className)} />;
}

export function TableCell({ className, ...rest }: TdHTMLAttributes<HTMLTableCellElement>) {
  return <td {...rest} className={cn('h-11 px-3 py-2 align-middle text-foreground first:ps-3 last:pe-3', className)} />;
}
