import { Check, ChevronDown, Minus, Plus, Xmark } from '@gravity-ui/icons';
import { useId, type KeyboardEventHandler, type ReactNode, type Ref } from 'react';
import {
  Button as AriaButton, Checkbox, CheckboxGroup, Group, Input, Label, ListBox, ListBoxItem, NumberField, Popover, Radio, RadioGroup,
  Select, SelectValue, Switch as AriaSwitch, Text as AriaText, ToggleButton, ToggleButtonGroup, type Key, type Selection,
} from 'react-aria-components';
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
      <span className="relative flex min-w-0 items-center">
        {startIcon && <Icon icon={startIcon} size="sm" color="secondary" className="pointer-events-none absolute start-2.5" />}
        <input id={id} ref={inputRef} type={type} value={value} placeholder={placeholder} disabled={isDisabled} readOnly={isReadOnly} required={isRequired}
          autoFocus={hasAutoFocus} autoComplete={autoComplete} name={htmlName} maxLength={maxLength} minLength={minLength} pattern={pattern}
          aria-label={ariaLabel ?? (typeof label === 'string' && isLabelHidden ? label : undefined)} aria-invalid={status?.type === 'error' || undefined}
          aria-describedby={describedBy(id, description)}
          className={cn('nw-input', size === 'sm' ? 'h-7 px-2 text-[13px]' : 'h-8 px-2.5', startIcon ? (size === 'sm' ? 'ps-7' : 'ps-8') : undefined, hasClear && value && 'pe-8', '[&::-webkit-search-cancel-button]:hidden')}
          onChange={(event) => onChange(event.target.value)} onKeyDown={onKeyDown} onBlur={onBlur} />
        {hasClear && value && !isDisabled && (
          <button type="button" aria-label={t('清除')} onClick={() => onChange('')}
            className="absolute end-1 flex size-6 items-center justify-center rounded-md text-muted hover:bg-foreground/[0.07] hover:text-foreground">
            <Xmark aria-hidden className="size-3.5" />
          </button>
        )}
      </span>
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
      <textarea id={id} value={value} rows={rows} placeholder={placeholder} disabled={isDisabled} readOnly={isReadOnly} required={isRequired} maxLength={htmlMaxLength}
        autoFocus={hasAutoFocus} aria-label={ariaLabel ?? (typeof label === 'string' && isLabelHidden ? label : undefined)} aria-invalid={status?.type === 'error' || undefined}
        aria-describedby={describedBy(id, description)} className="nw-input block resize-y px-2.5 py-2 leading-6"
        onChange={(event) => onChange(event.target.value)} onKeyDown={onKeyDown} />
    </Field>
  );
}

export function NumberInput({ label, isLabelHidden, description, status, isRequired, isDisabled, containerClassName, value, onChange, min, max, step, formatOptions, 'aria-label': ariaLabel }: FieldBase & {
  value: number; onChange: (value: number) => void; min?: number; max?: number; step?: number; formatOptions?: Intl.NumberFormatOptions; 'aria-label'?: string;
}) {
  return (
    <NumberField value={value} onChange={onChange} minValue={min} maxValue={max} step={step} formatOptions={formatOptions} isDisabled={isDisabled} isRequired={isRequired}
      isInvalid={status?.type === 'error'} aria-label={ariaLabel ?? (typeof label === 'string' && isLabelHidden ? label : undefined)} className={cn('flex min-w-0 flex-col gap-1.5', containerClassName)}>
      {label !== undefined && <Label className={cn(labelClass, isLabelHidden && 'sr-only')}>{label}</Label>}
      <Group className="nw-input flex h-8 items-stretch overflow-hidden">
        <Input className="min-w-0 flex-1 bg-transparent px-2.5 tabular-nums outline-none" />
        <AriaButton slot="decrement" aria-label={t('减少')} className="flex w-7 items-center justify-center border-s border-border text-muted outline-none hover:bg-foreground/[0.06] hover:text-foreground disabled:opacity-40"><Minus aria-hidden className="size-3" /></AriaButton>
        <AriaButton slot="increment" aria-label={t('增加')} className="flex w-7 items-center justify-center border-s border-border text-muted outline-none hover:bg-foreground/[0.06] hover:text-foreground disabled:opacity-40"><Plus aria-hidden className="size-3" /></AriaButton>
      </Group>
      {description && <AriaText slot="description" className={descriptionClass}>{description}</AriaText>}
      {status && <FieldStatus type={status.type} message={status.message} />}
    </NumberField>
  );
}

// 开关：立即生效的布尔设置。
export function Switch({ label, description, value, onChange, isDisabled, isLabelHidden, size = 'md', className }: {
  label: ReactNode; description?: ReactNode; value: boolean; onChange: (value: boolean) => void; isDisabled?: boolean; isLabelHidden?: boolean; size?: 'sm' | 'md'; className?: string;
}) {
  return (
    <AriaSwitch isSelected={value} onChange={onChange} isDisabled={isDisabled} aria-label={isLabelHidden && typeof label === 'string' ? label : undefined}
      className={cn('group/switch flex min-w-0 cursor-pointer items-start gap-2.5 data-[disabled]:cursor-not-allowed data-[disabled]:opacity-50', className)}>
      <span className={cn('relative mt-0.5 flex shrink-0 items-center rounded-full border border-transparent bg-default transition-colors group-data-[selected]/switch:bg-accent group-data-[focus-visible]/switch:outline-2 group-data-[focus-visible]/switch:outline-offset-2 group-data-[focus-visible]/switch:outline-focus',
        size === 'sm' ? 'h-4 w-7' : 'h-5 w-9')}>
        <span className={cn('absolute rounded-full bg-surface shadow-sm transition-transform duration-150 group-data-[selected]/switch:bg-accent-foreground',
          size === 'sm' ? 'start-0.5 size-3 group-data-[selected]/switch:translate-x-3 rtl:group-data-[selected]/switch:-translate-x-3' : 'start-0.5 size-4 group-data-[selected]/switch:translate-x-4 rtl:group-data-[selected]/switch:-translate-x-4')} />
      </span>
      {!isLabelHidden && (
        <span className="flex min-w-0 flex-col">
          <span className="text-sm font-medium text-foreground">{label}</span>
          {description && <span className={descriptionClass}>{description}</span>}
        </span>
      )}
    </AriaSwitch>
  );
}

function CheckBox() {
  return (
    <span className="mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-[4px] border border-foreground/30 bg-field-background transition-colors group-data-[selected]/check:border-accent group-data-[selected]/check:bg-accent group-data-[focus-visible]/check:outline-2 group-data-[focus-visible]/check:outline-offset-2 group-data-[focus-visible]/check:outline-focus">
      <Check aria-hidden className="size-3 text-accent-foreground opacity-0 group-data-[selected]/check:opacity-100" />
    </span>
  );
}

function OptionText({ label, description, isLabelHidden }: { label: ReactNode; description?: ReactNode; isLabelHidden?: boolean }) {
  if (isLabelHidden) return null;
  return (
    <span className="flex min-w-0 flex-col">
      <span className="text-sm text-foreground">{label}</span>
      {description && <span className={descriptionClass}>{description}</span>}
    </span>
  );
}

const checkClass = 'group/check flex min-w-0 cursor-pointer items-start gap-2 data-[disabled]:cursor-not-allowed data-[disabled]:opacity-50';

export function CheckboxInput({ label, description, value, onChange, isDisabled, isLabelHidden, className }: {
  label: ReactNode; description?: ReactNode; value: boolean; onChange: (value: boolean) => void; isDisabled?: boolean; isLabelHidden?: boolean; className?: string;
}) {
  return (
    <Checkbox isSelected={value} onChange={onChange} isDisabled={isDisabled} aria-label={isLabelHidden && typeof label === 'string' ? label : undefined} className={cn(checkClass, className)}>
      <CheckBox /><OptionText label={label} description={description} isLabelHidden={isLabelHidden} />
    </Checkbox>
  );
}

export function CheckboxList({ label, description, value, onChange, isDisabled, isLabelHidden, containerClassName, children }: {
  label: ReactNode; description?: ReactNode; value: string[]; onChange: (value: string[]) => void; isDisabled?: boolean; isLabelHidden?: boolean; containerClassName?: string; children: ReactNode;
}) {
  return (
    <CheckboxGroup value={value} onChange={onChange} isDisabled={isDisabled} aria-label={isLabelHidden && typeof label === 'string' ? label : undefined} className={cn('flex flex-col gap-2', containerClassName)}>
      {!isLabelHidden && <Label className={labelClass}>{label}</Label>}
      <span className="flex flex-col gap-2">{children}</span>
      {description && <AriaText slot="description" className={descriptionClass}>{description}</AriaText>}
    </CheckboxGroup>
  );
}

export function CheckboxListItem({ value, label, description, isDisabled }: { value: string; label: ReactNode; description?: ReactNode; isDisabled?: boolean }) {
  return <Checkbox value={value} isDisabled={isDisabled} className={checkClass}><CheckBox /><OptionText label={label} description={description} /></Checkbox>;
}

export function RadioList({ label, description, value, onChange, isDisabled, isLabelHidden, orientation = 'vertical', containerClassName, children }: {
  label: ReactNode; description?: ReactNode; value: string; onChange: (value: string) => void; isDisabled?: boolean; isLabelHidden?: boolean;
  orientation?: 'horizontal' | 'vertical'; containerClassName?: string; children: ReactNode;
}) {
  return (
    <RadioGroup value={value} onChange={onChange} isDisabled={isDisabled} orientation={orientation} aria-label={isLabelHidden && typeof label === 'string' ? label : undefined}
      className={cn('flex flex-col gap-2', containerClassName)}>
      {!isLabelHidden && <Label className={labelClass}>{label}</Label>}
      <span className={cn('flex gap-x-5 gap-y-2', orientation === 'horizontal' ? 'flex-row flex-wrap' : 'flex-col')}>{children}</span>
      {description && <AriaText slot="description" className={descriptionClass}>{description}</AriaText>}
    </RadioGroup>
  );
}

export function RadioListItem({ value, label, description, isDisabled }: { value: string; label: ReactNode; description?: ReactNode; isDisabled?: boolean }) {
  return (
    <Radio value={value} isDisabled={isDisabled} className="group/radio flex min-w-0 cursor-pointer items-start gap-2 data-[disabled]:cursor-not-allowed data-[disabled]:opacity-50">
      <span className="mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full border border-foreground/30 bg-field-background transition-colors group-data-[selected]/radio:border-accent group-data-[focus-visible]/radio:outline-2 group-data-[focus-visible]/radio:outline-offset-2 group-data-[focus-visible]/radio:outline-focus">
        <span className="size-2 rounded-full bg-accent opacity-0 group-data-[selected]/radio:opacity-100" />
      </span>
      <OptionText label={label} description={description} />
    </Radio>
  );
}

export type SelectorOption = { value: string; label: ReactNode; description?: ReactNode; isDisabled?: boolean; disabled?: boolean; text?: string };

// 下拉选择：选项在弹层列表里，键盘上下键和首字母都可用。
export function Selector({ label, isLabelHidden, description, status, isRequired, isDisabled, containerClassName, value, onChange, options, placeholder = t('请选择'), size = 'md', 'aria-label': ariaLabel }: FieldBase & {
  value?: string | null; onChange: (value: string) => void; options: SelectorOption[]; placeholder?: string; size?: 'sm' | 'md'; variant?: string; hasSearch?: boolean; 'aria-label'?: string;
}) {
  return (
    <Select selectedKey={value ?? null} onSelectionChange={(key: Key | null) => { if (key !== null) onChange(String(key)); }} isDisabled={isDisabled} isRequired={isRequired}
      isInvalid={status?.type === 'error'} placeholder={placeholder} aria-label={ariaLabel ?? (typeof label === 'string' && isLabelHidden ? label : undefined)}
      className={cn('flex min-w-0 flex-col gap-1.5', containerClassName)}>
      {label !== undefined && <Label className={cn(labelClass, isLabelHidden && 'sr-only')}>{label}</Label>}
      <AriaButton className={cn('nw-input flex items-center gap-2 text-start outline-none data-[focus-visible]:border-focus data-[pressed]:border-focus', size === 'sm' ? 'h-7 px-2 text-[13px]' : 'h-8 px-2.5')}>
        <SelectValue className="min-w-0 flex-1 truncate data-[placeholder]:text-muted">{({ isPlaceholder, selectedText }) => isPlaceholder ? placeholder : selectedText}</SelectValue>
        <ChevronDown aria-hidden className="size-3.5 shrink-0 text-muted" />
      </AriaButton>
      {description && <AriaText slot="description" className={descriptionClass}>{description}</AriaText>}
      {status && <FieldStatus type={status.type} message={status.message} />}
      <Popover offset={4} className="nw-pop z-[65] min-w-[var(--trigger-width)] max-w-[calc(100vw-1rem)] overflow-auto rounded-[var(--nw-radius-control)] border border-border bg-overlay p-1 text-foreground shadow-overlay outline-none">
        <ListBox className="outline-none">
          {options.map((option) => (
            <ListBoxItem key={option.value} id={option.value} textValue={option.text ?? (typeof option.label === 'string' ? option.label : option.value)} isDisabled={option.isDisabled ?? option.disabled}
              className={({ isFocused, isDisabled: disabled }) => cn('group/option flex cursor-default items-start gap-2 rounded-[calc(var(--nw-radius-control)-2px)] px-2 py-1.5 text-sm outline-none', isFocused && 'bg-foreground/[0.07]', disabled && 'opacity-45')}>
              {({ isSelected }) => <>
                <span className="flex min-w-0 flex-1 flex-col">
                  <span className="truncate">{option.label}</span>
                  {option.description && <span className="text-xs text-muted">{option.description}</span>}
                </span>
                <Check aria-hidden className={cn('mt-0.5 size-3.5 shrink-0', isSelected ? 'opacity-100' : 'opacity-0')} />
              </>}
            </ListBoxItem>
          ))}
        </ListBox>
      </Popover>
    </Select>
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
