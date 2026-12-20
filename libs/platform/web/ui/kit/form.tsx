import { Button as FluentButton, Checkbox, Dropdown, Input, Option, Radio, RadioGroup, SpinButton, Switch as FluentSwitch, Textarea } from '@fluentui/react-components';
import { DismissRegular as Xmark } from '@fluentui/react-icons';
import { createContext, useContext, useId, type KeyboardEventHandler, type ReactNode, type Ref } from 'react';
import { ToggleButton, ToggleButtonGroup, type Selection } from 'react-aria-components';
import { cn } from '../dom';
import { kt as t } from './strings';
import { Icon, IconSlot, type IconName, type IconSource } from './icon';

export type FieldStatusValue = { type: 'error' | 'warning' | 'success'; message: string };

type FieldBase = {
  label?: ReactNode;
  isLabelHidden?: boolean;
  description?: ReactNode;
  status?: FieldStatusValue;
  isRequired?: boolean;
  isDisabled?: boolean;
  containerClassName?: string;
};

const labelClass = 'text-[13px] font-medium leading-5 text-foreground';
const descriptionClass = 'text-xs leading-5 text-muted';

export function FieldStatus({ type, message }: { type: FieldStatusValue['type']; message: string; variant?: 'detached' | 'attached' }) {
  return <span role={type === 'error' ? 'alert' : undefined} className={cn('text-xs leading-5', type === 'error' ? 'text-danger' : type === 'warning' ? 'text-warning' : 'text-success')}>{message}</span>;
}

// 字段外框：标签在上，控件居中，说明和校验信息在控件下方（同一行的控件因此上沿对齐）。
export function Field({ inputID, label, isLabelHidden, description, status, isRequired, className, children }: FieldBase & {
  inputID: string; className?: string; isDisabled?: boolean; children: ReactNode;
}) {
  return (
    <div className={cn('flex min-w-0 flex-col gap-1.5', className)}>
      {label !== undefined && label !== '' && <label htmlFor={inputID} className={cn(labelClass, isLabelHidden && 'sr-only')}>{label}{isRequired && <span className="sr-only">{t('（必填）')}</span>}</label>}
      {children}
      {description && <span id={`${inputID}-description`} className={descriptionClass}>{description}</span>}
      {status && <FieldStatus type={status.type} message={status.message} />}
    </div>
  );
}

function describedBy(id: string, description: ReactNode) {
  return description ? `${id}-description` : undefined;
}

export function TextInput({ label, isLabelHidden, description, status, isRequired, isDisabled, isReadOnly, containerClassName, value, onChange, placeholder, type = 'text', size = 'md', startIcon, hasClear, hasAutoFocus, autoComplete, htmlName, maxLength, minLength, pattern, onKeyDown, onBlur, inputRef, 'aria-label': ariaLabel }: FieldBase & {
  value: string; onChange: (value: string) => void; placeholder?: string; type?: 'text' | 'password' | 'email' | 'url' | 'search' | 'tel' | 'datetime-local';
  size?: 'sm' | 'md'; startIcon?: IconName | IconSource; hasClear?: boolean; hasAutoFocus?: boolean; autoComplete?: string; htmlName?: string; isReadOnly?: boolean;
  maxLength?: number; minLength?: number; pattern?: string; onKeyDown?: KeyboardEventHandler<HTMLInputElement>; onBlur?: () => void; inputRef?: Ref<HTMLInputElement>; 'aria-label'?: string;
}) {
  const id = useId();
  return (
    <Field inputID={id} label={label} isLabelHidden={isLabelHidden} description={description} status={status} isRequired={isRequired} className={containerClassName}>
      <Input id={id} input={{ ref: inputRef, className: '[&::-webkit-search-cancel-button]:hidden' }} type={type} value={value} placeholder={placeholder} disabled={isDisabled} readOnly={isReadOnly} required={isRequired}
        autoFocus={hasAutoFocus} autoComplete={autoComplete} name={htmlName} maxLength={maxLength} minLength={minLength} pattern={pattern} size={size === 'sm' ? 'small' : 'medium'}
        aria-label={ariaLabel ?? (typeof label === 'string' && isLabelHidden ? label : undefined)} aria-invalid={status?.type === 'error' || undefined}
        aria-describedby={describedBy(id, description)} className="w-full min-w-0"
        contentBefore={startIcon ? <Icon icon={startIcon} size="md" color="secondary" /> : undefined}
        contentAfter={hasClear && value && !isDisabled ? (
          <FluentButton appearance="transparent" size="small" aria-label={t('清除')} icon={<Xmark />} onClick={() => onChange('')} />
        ) : undefined}
        onChange={(_, data) => onChange(data.value)} onKeyDown={onKeyDown} onBlur={onBlur} />
    </Field>
  );
}

export function TextArea({ label, isLabelHidden, description, status, isRequired, isDisabled, isReadOnly, containerClassName, value, onChange, placeholder, rows = 4, htmlMaxLength, hasAutoFocus, onKeyDown, 'aria-label': ariaLabel }: FieldBase & {
  value: string; onChange: (value: string) => void; placeholder?: string; rows?: number; htmlMaxLength?: number; isReadOnly?: boolean; hasAutoFocus?: boolean;
  onKeyDown?: KeyboardEventHandler<HTMLTextAreaElement>; 'aria-label'?: string;
}) {
  const id = useId();
  return (
    <Field inputID={id} label={label} isLabelHidden={isLabelHidden} description={description} status={status} isRequired={isRequired} className={containerClassName}>
      <Textarea id={id} value={value} rows={rows} placeholder={placeholder} disabled={isDisabled} readOnly={isReadOnly} required={isRequired} maxLength={htmlMaxLength}
        autoFocus={hasAutoFocus} aria-label={ariaLabel ?? (typeof label === 'string' && isLabelHidden ? label : undefined)} aria-invalid={status?.type === 'error' || undefined}
        aria-describedby={describedBy(id, description)} resize="vertical" className="w-full"
        onChange={(_, data) => onChange(data.value)} onKeyDown={onKeyDown} />
    </Field>
  );
}

export function NumberInput({ label, isLabelHidden, description, status, isRequired, isDisabled, containerClassName, value, onChange, min, max, step, formatOptions, 'aria-label': ariaLabel }: FieldBase & {
  value: number; onChange: (value: number) => void; min?: number; max?: number; step?: number; formatOptions?: Intl.NumberFormatOptions; 'aria-label'?: string;
}) {
  const id = useId();
  const format = formatOptions ? new Intl.NumberFormat(document.documentElement.lang || undefined, formatOptions) : null;
  return (
    <Field inputID={id} label={label} isLabelHidden={isLabelHidden} description={description} status={status} isRequired={isRequired} className={containerClassName}>
      <SpinButton id={id} value={value} min={min} max={max} step={step} disabled={isDisabled} required={isRequired} className="w-full"
        displayValue={format ? format.format(value) : undefined} aria-invalid={status?.type === 'error' || undefined}
        aria-label={ariaLabel ?? (typeof label === 'string' && isLabelHidden ? label : undefined)} aria-describedby={describedBy(id, description)}
        onChange={(_, data) => {
          const next = data.value ?? (data.displayValue !== undefined ? Number(data.displayValue.replace(/[^0-9.+-]/g, '')) : NaN);
          if (Number.isFinite(next)) onChange(Math.min(max ?? Infinity, Math.max(min ?? -Infinity, next as number)));
        }} />
    </Field>
  );
}

// 开关（Fluent 2 Switch）：立即生效的布尔设置。
export function Switch({ label, description, value, onChange, isDisabled, isLabelHidden, className }: {
  label: ReactNode; description?: ReactNode; value: boolean; onChange: (value: boolean) => void; isDisabled?: boolean; isLabelHidden?: boolean; size?: 'sm' | 'md'; className?: string;
}) {
  return (
    <span className={cn('flex min-w-0 flex-col', className)}>
      <FluentSwitch checked={value} disabled={isDisabled} onChange={(_, data) => onChange(data.checked)} className="-ms-2"
        aria-label={isLabelHidden && typeof label === 'string' ? label : undefined} label={isLabelHidden ? undefined : <span className="font-medium text-foreground">{label}</span>} />
      {!isLabelHidden && description && <span className={cn(descriptionClass, 'ps-[42px] -mt-1.5')}>{description}</span>}
    </span>
  );
}

function OptionText({ label, description }: { label: ReactNode; description?: ReactNode }) {
  return (
    <span className="flex min-w-0 flex-col">
      <span className="text-sm text-foreground">{label}</span>
      {description && <span className={descriptionClass}>{description}</span>}
    </span>
  );
}

// 复选框（Fluent 2 Checkbox）。
export function CheckboxInput({ label, description, value, onChange, isDisabled, isLabelHidden, className }: {
  label: ReactNode; description?: ReactNode; value: boolean | 'mixed'; onChange: (value: boolean) => void; isDisabled?: boolean; isLabelHidden?: boolean; className?: string;
}) {
  return (
    <Checkbox checked={value} disabled={isDisabled} onChange={(_, data) => onChange(data.checked === true)} className={cn('-ms-2 items-start', className)}
      aria-label={isLabelHidden && typeof label === 'string' ? label : undefined} label={isLabelHidden ? undefined : <OptionText label={label} description={description} />} />
  );
}

const CheckboxListContext = createContext<{ value: string[]; onChange: (value: string[]) => void; isDisabled?: boolean }>({ value: [], onChange: () => {} });

export function CheckboxList({ label, description, value, onChange, isDisabled, isLabelHidden, containerClassName, children }: {
  label: ReactNode; description?: ReactNode; value: string[]; onChange: (value: string[]) => void; isDisabled?: boolean; isLabelHidden?: boolean; containerClassName?: string; children: ReactNode;
}) {
  const id = useId();
  return (
    <div role="group" aria-labelledby={isLabelHidden ? undefined : id} aria-label={isLabelHidden && typeof label === 'string' ? label : undefined} className={cn('flex flex-col gap-1', containerClassName)}>
      {!isLabelHidden && <span id={id} className={labelClass}>{label}</span>}
      <CheckboxListContext.Provider value={{ value, onChange, isDisabled }}><span className="flex flex-col">{children}</span></CheckboxListContext.Provider>
      {description && <span className={descriptionClass}>{description}</span>}
    </div>
  );
}

export function CheckboxListItem({ value, label, description, isDisabled }: { value: string; label: ReactNode; description?: ReactNode; isDisabled?: boolean }) {
  const group = useContext(CheckboxListContext);
  const checked = group.value.includes(value);
  return <CheckboxInput label={label} description={description} value={checked} isDisabled={isDisabled || group.isDisabled}
    onChange={(on) => group.onChange(on ? [...group.value, value] : group.value.filter((item) => item !== value))} />;
}

// 单选组（Fluent 2 RadioGroup）。
export function RadioList({ label, description, value, onChange, isDisabled, isLabelHidden, orientation = 'vertical', containerClassName, children }: {
  label: ReactNode; description?: ReactNode; value: string; onChange: (value: string) => void; isDisabled?: boolean; isLabelHidden?: boolean;
  orientation?: 'horizontal' | 'vertical'; containerClassName?: string; children: ReactNode;
}) {
  const id = useId();
  return (
    <div className={cn('flex flex-col gap-1', containerClassName)}>
      {!isLabelHidden && <span id={id} className={labelClass}>{label}</span>}
      <RadioGroup value={value} onChange={(_, data) => onChange(data.value)} disabled={isDisabled} layout={orientation} className="-ms-2"
        aria-labelledby={isLabelHidden ? undefined : id} aria-label={isLabelHidden && typeof label === 'string' ? label : undefined}>
        {children}
      </RadioGroup>
      {description && <span className={descriptionClass}>{description}</span>}
    </div>
  );
}

export function RadioListItem({ value, label, description, isDisabled }: { value: string; label: ReactNode; description?: ReactNode; isDisabled?: boolean }) {
  return <Radio value={value} disabled={isDisabled} className="items-start" label={<OptionText label={label} description={description} />} />;
}

export type SelectorOption = { value: string; label: ReactNode; description?: ReactNode; isDisabled?: boolean; disabled?: boolean; text?: string };

// 下拉选择（Fluent 2 Dropdown）：选项在弹层列表里，键盘上下键和首字母都可用。
export function Selector({ label, isLabelHidden, description, status, isRequired, isDisabled, containerClassName, value, onChange, options, placeholder = t('请选择'), size = 'md', 'aria-label': ariaLabel }: FieldBase & {
  value?: string | null; onChange: (value: string) => void; options: SelectorOption[]; placeholder?: string; size?: 'sm' | 'md'; variant?: string; hasSearch?: boolean; 'aria-label'?: string;
}) {
  const id = useId();
  const selected = options.find((option) => option.value === value);
  const text = (option: SelectorOption) => option.text ?? (typeof option.label === 'string' ? option.label : option.value);
  return (
    <Field inputID={id} label={label} isLabelHidden={isLabelHidden} description={description} status={status} isRequired={isRequired} className={containerClassName}>
      <Dropdown id={id} value={selected ? text(selected) : ''} selectedOptions={value ? [value] : []} placeholder={placeholder} disabled={isDisabled} size={size === 'sm' ? 'small' : 'medium'}
        aria-label={ariaLabel ?? (typeof label === 'string' && isLabelHidden ? label : undefined)} aria-invalid={status?.type === 'error' || undefined}
        aria-describedby={describedBy(id, description)} className="w-full min-w-0" button={{ className: 'min-w-0 truncate' }}
        onOptionSelect={(_, data) => { if (data.optionValue !== undefined) onChange(data.optionValue); }}>
        {options.map((option) => (
          <Option key={option.value} value={option.value} text={text(option)} disabled={option.isDisabled ?? option.disabled}>
            <span className="flex min-w-0 flex-col">
              <span className="truncate">{option.label}</span>
              {option.description && <span className="text-xs text-muted">{option.description}</span>}
            </span>
          </Option>
        ))}
      </Dropdown>
    </Field>
  );
}

// 分段切换：两三个互斥视图之间切换。
export function SegmentedControl({ label, value, onChange, size = 'md', layout, className, children }: {
  label: string; value: string; onChange: (value: string) => void; size?: 'sm' | 'md'; layout?: 'fill' | 'hug'; className?: string; children: ReactNode;
}) {
  return (
    <ToggleButtonGroup aria-label={label} selectionMode="single" disallowEmptySelection selectedKeys={[value]} data-size={size}
      onSelectionChange={(keys: Selection) => { if (keys !== 'all') { const [next] = [...keys]; if (next !== undefined) onChange(String(next)); } }}
      className={cn('group/segments inline-flex shrink-0 rounded-[var(--nw-radius-control)] bg-default p-0.5', layout === 'fill' && 'flex w-full [&>*]:flex-1', className)}>
      {children}
    </ToggleButtonGroup>
  );
}

export function SegmentedControlItem({ value, label, icon, isLabelHidden }: { value: string; label: string; icon?: IconSource; isLabelHidden?: boolean }) {
  return (
    <ToggleButton id={value} aria-label={isLabelHidden ? label : undefined}
      className="flex h-7 items-center justify-center gap-1.5 rounded-[calc(var(--nw-radius-control)-2px)] px-2.5 text-[13px] font-medium text-muted outline-none transition-colors hover:text-foreground group-data-[size=sm]/segments:h-6 group-data-[size=sm]/segments:px-2 data-[selected]:bg-surface data-[selected]:text-foreground data-[selected]:shadow-sm data-[focus-visible]:outline-2 data-[focus-visible]:outline-focus">
      <IconSlot icon={icon} className="size-3.5" />{!isLabelHidden && label}
    </ToggleButton>
  );
}
