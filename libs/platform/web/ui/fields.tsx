import { Button } from '@astryxdesign/core/Button';
import { CheckboxInput } from '@astryxdesign/core/CheckboxInput';
import { CheckboxList, CheckboxListItem } from '@astryxdesign/core/CheckboxList';
import { Field } from '@astryxdesign/core/Field';
import { VStack } from '@astryxdesign/core/Layout';
import { NumberInput as AstryxNumberInput } from '@astryxdesign/core/NumberInput';
import { RadioList, RadioListItem } from '@astryxdesign/core/RadioList';
import { Selector } from '@astryxdesign/core/Selector';
import { Switch } from '@astryxdesign/core/Switch';
import { TextArea } from '@astryxdesign/core/TextArea';
import { TextInput as AstryxTextInput } from '@astryxdesign/core/TextInput';
import { useId, useRef, type ReactNode } from 'react';
import { cn } from './hooks';
import { t } from './i18n';

// 表单控件共用标签、说明和字段校验状态，全部基于 Astryx 组件。

type Variant = 'primary' | 'secondary';
type Common = {
  label?: ReactNode;
  description?: ReactNode;
  error?: string | null;
  isRequired?: boolean;
  isDisabled?: boolean;
  className?: string;
  variant?: Variant;
  'aria-label'?: string;
};

function labelText(label: ReactNode | undefined, fallback?: string): string {
  if (typeof label === 'string') return label;
  if (typeof label === 'number') return String(label);
  return fallback ?? '';
}

export function TextInput({ label, description, error, isRequired, isDisabled, className, value, onChange, placeholder, type = 'text', maxLength, minLength, pattern, autoComplete, autoFocus, isReadOnly, name, onBlur, validate, ...rest }: Common & {
  value: string; onChange: (value: string) => void; placeholder?: string; type?: 'text' | 'password' | 'email' | 'url' | 'search' | 'tel' | 'datetime-local';
  maxLength?: number; minLength?: number; pattern?: string; autoComplete?: string; autoFocus?: boolean; isReadOnly?: boolean; name?: string;
  onBlur?: () => void; validate?: (value: string) => string | null | undefined;
}) {
  const fieldId = useId();
  const validationError = error || (value && validate ? validate(value) : null) || undefined;
  const descText = typeof description === 'string' ? description : undefined;
  if (type === 'datetime-local') {
    return (
      <Field inputID={fieldId} label={labelText(label, rest['aria-label'])} isLabelHidden={!label} description={descText}
        isRequired={isRequired} isDisabled={isDisabled}
        status={validationError ? { type: 'error', message: validationError } : undefined}
        className={cn('w-full', className)}>
        <input
          id={fieldId}
          aria-label={rest['aria-label'] ?? labelText(label)}
          autoComplete={autoComplete}
          autoFocus={autoFocus}
          className="h-9 w-full rounded-lg border border-border bg-field-background px-3 text-sm text-foreground outline-none focus:border-focus"
          disabled={isDisabled}
          maxLength={maxLength}
          minLength={minLength}
          name={name}
          pattern={pattern}
          placeholder={placeholder}
          readOnly={isReadOnly}
          required={isRequired}
          type="datetime-local"
          value={value}
          onBlur={onBlur}
          onChange={(event) => onChange(event.target.value)}
        />
      </Field>
    );
  }
  return (
    <AstryxTextInput
      autoComplete={autoComplete}
      containerClassName={cn('w-full', className)}
      description={descText}
      hasAutoFocus={autoFocus}
      htmlName={name}
      isDisabled={isDisabled}
      isLabelHidden={!label}
      isReadOnly={isReadOnly}
      isRequired={isRequired}
      label={labelText(label, rest['aria-label'])}
      placeholder={placeholder}
      status={validationError ? { type: 'error', message: validationError } : undefined}
      type={type}
      value={value}
      onBlur={onBlur}
      onChange={(next) => {
        if (maxLength && next.length > maxLength) return;
        onChange(next);
      }}
    />
  );
}

export function TextAreaInput({ label, description, error, isRequired, isDisabled, className, value, onChange, placeholder, rows = 4, maxLength, isReadOnly, ...rest }: Omit<Common, 'label' | 'description'> & {
  label?: string; description?: string; value: string; onChange: (value: string) => void; placeholder?: string; rows?: number; maxLength?: number; isReadOnly?: boolean;
}) {
  return (
    <TextArea label={label ?? rest['aria-label'] ?? ''} isLabelHidden={!label} description={description}
      containerClassName={cn('w-full', className)} status={error ? { type: 'error', message: error } : undefined}
      isDisabled={isDisabled} isRequired={isRequired} isReadOnly={isReadOnly}
      value={value} onChange={onChange} placeholder={placeholder} rows={rows} htmlMaxLength={maxLength} />
  );
}

export function NumberInput({ label, description, error, isRequired, isDisabled, className, value, onChange, minValue, maxValue, step, formatOptions, ...rest }: Common & {
  value: number; onChange: (value: number) => void; minValue?: number; maxValue?: number; step?: number; formatOptions?: Intl.NumberFormatOptions;
}) {
  const formatter = formatOptions ? new Intl.NumberFormat(undefined, formatOptions) : undefined;
  return (
    <AstryxNumberInput
      containerClassName={cn('w-full', className)}
      description={typeof description === 'string' ? description : undefined}
      formatValue={formatter ? (next) => formatter.format(next) : undefined}
      hasNumberSteppers
      isDisabled={isDisabled}
      isLabelHidden={!label}
      isRequired={isRequired}
      label={labelText(label, rest['aria-label'])}
      max={maxValue}
      min={minValue}
      status={error ? { type: 'error', message: error } : undefined}
      step={step}
      value={value}
      onChange={(next) => onChange(typeof next === 'number' && Number.isFinite(next) ? next : (minValue ?? 0))}
    />
  );
}

export type Option<V extends string = string> = { value: V; label: ReactNode; text?: string; description?: ReactNode; disabled?: boolean };

export function SelectInput<V extends string>({ label, description, error, isRequired, isDisabled, className, variant = 'secondary', value, onChange, options, searchable = false, placeholder = t('请选择'), ...rest }: Omit<Common, 'label' | 'description'> & {
  label?: string; description?: string; value: V | '' | null; onChange: (value: V) => void;
  options: { value: V; label: string; description?: string; disabled?: boolean }[]; searchable?: boolean; placeholder?: string;
}) {
  return (
    <Selector label={label ?? rest['aria-label'] ?? placeholder} isLabelHidden={!label} description={description}
      containerClassName={cn('w-full', className)} status={error ? { type: 'error', message: error } : undefined}
      variant={variant === 'primary' ? 'input' : 'secondary'} isDisabled={isDisabled} isRequired={isRequired}
      options={options} hasSearch={searchable} placeholder={placeholder} value={value ?? undefined} onChange={(next) => onChange(next as V)} />
  );
}

export function SwitchInput({ label, description, isSelected, onChange, isDisabled, className, size = 'md' }: {
  label: string; description?: string; isSelected: boolean; onChange: (value: boolean) => void; isDisabled?: boolean; className?: string; size?: 'sm' | 'md' | 'lg';
}) {
  return <Switch className={className} label={label} description={description}
    isDisabled={isDisabled} value={isSelected} size={size === 'lg' ? 'md' : size} onChange={onChange} />;
}

export function CheckInput({ children, description, isSelected, onChange, isDisabled, className, ...rest }: {
  children?: ReactNode; description?: ReactNode; isSelected: boolean; onChange: (value: boolean) => void; isDisabled?: boolean; className?: string; variant?: Variant; 'aria-label'?: string;
}) {
  return (
    <CheckboxInput
      className={className}
      description={typeof description === 'string' ? description : undefined}
      isDisabled={isDisabled}
      isLabelHidden={!children}
      label={labelText(children, rest['aria-label'])}
      value={isSelected}
      onChange={onChange}
    />
  );
}

export function CheckGroupInput<V extends string>({ label, description, value, onChange, options, isDisabled, className }: {
  label?: ReactNode; description?: ReactNode; value: V[]; onChange: (value: V[]) => void; options: Option<V>[]; isDisabled?: boolean; className?: string; columns?: 1 | 2 | 3;
}) {
  return (
    <CheckboxList
      containerClassName={className}
      description={typeof description === 'string' ? description : undefined}
      isDisabled={isDisabled}
      isLabelHidden={!label}
      label={labelText(label)}
      value={value}
      onChange={(next) => onChange(next as V[])}
    >
      {options.map((option) => (
        <CheckboxListItem
          key={option.value}
          description={option.description}
          isDisabled={option.disabled}
          label={option.label}
          value={option.value}
        />
      ))}
    </CheckboxList>
  );
}

export function RadioInput<V extends string>({ label, description, value, onChange, options, isDisabled, className, orientation = 'horizontal' }: {
  label?: ReactNode; description?: ReactNode; value: V; onChange: (value: V) => void; options: Option<V>[]; isDisabled?: boolean; className?: string; orientation?: 'horizontal' | 'vertical';
}) {
  return (
    <RadioList
      containerClassName={className}
      description={typeof description === 'string' ? description : undefined}
      isDisabled={isDisabled}
      isLabelHidden={!label}
      label={labelText(label)}
      orientation={orientation}
      value={value}
      onChange={(next) => onChange(next as V)}
    >
      {options.map((option) => (
        <RadioListItem
          key={option.value}
          description={option.description}
          isDisabled={option.disabled}
          label={option.label}
          value={option.value}
        />
      ))}
    </RadioList>
  );
}

// 用按钮打开系统文件选择窗口，选中文件后立即交给调用方。
export function FileButton({ accept, onFile, children, isDisabled, isPending, variant = 'secondary', size = 'md', className, icon }: {
  accept?: string; onFile: (file: File) => void; children: string; icon?: ReactNode; isDisabled?: boolean; isPending?: boolean;
  variant?: 'primary' | 'secondary' | 'tertiary' | 'outline' | 'ghost'; size?: 'sm' | 'md' | 'lg'; className?: string;
}) {
  const input = useRef<HTMLInputElement>(null);
  return (
    <>
      <Button label={children} icon={icon} className={className} isDisabled={isDisabled} isLoading={isPending} size={size}
        variant={variant === 'tertiary' || variant === 'ghost' ? 'ghost' : variant === 'outline' ? 'secondary' : variant}
        onClick={() => input.current?.click()} />
      <input
        ref={input}
        accept={accept}
        className="hidden"
        type="file"
        onChange={(event) => {
          const file = event.target.files?.[0];
          event.target.value = '';
          if (file) onFile(file);
        }}
      />
    </>
  );
}

// 颜色：左侧色块是浏览器取色器，右侧可直接输入 #RRGGBB。
export function ColorInput({ label, description, value, onChange, placeholder = '#2563EB', isRequired, isDisabled, className }: {
  label: string; description?: ReactNode; value: string; onChange: (value: string) => void; placeholder?: string; isRequired?: boolean; isDisabled?: boolean; className?: string;
}) {
  const fieldId = useId();
  const valid = /^#[0-9A-Fa-f]{6}$/.test(value);
  return (
    <Field
      className={cn('w-full', className)}
      description={typeof description === 'string' ? description : undefined}
      inputID={fieldId}
      isDisabled={isDisabled}
      isRequired={isRequired}
      label={label}
      status={value && !valid ? { type: 'error', message: t('请输入 #RRGGBB 格式，例如 #2563EB') } : undefined}
    >
      <div className="flex items-start gap-2">
        <label className="relative size-9 shrink-0 cursor-pointer overflow-hidden rounded-xl border border-border shadow-field" style={{ background: valid ? value : 'transparent' }} title={t('选择颜色')}>
          <input aria-label={t('{0}：选择颜色', label)} className="absolute inset-0 cursor-pointer opacity-0" disabled={isDisabled} type="color" value={valid ? value : '#000000'} onChange={(event) => onChange(event.target.value.toUpperCase())} />
        </label>
        <TextInput
          aria-label={label}
          className="min-w-0 flex-1"
          isDisabled={isDisabled}
          isRequired={isRequired}
          placeholder={placeholder}
          value={value}
          onChange={(next) => onChange(next.trim())}
        />
      </div>
    </Field>
  );
}

export function FormGrid({ children, className, columns = 2 }: { children: ReactNode; className?: string; columns?: 1 | 2 | 3 }) {
  return <VStack className={cn('!grid gap-4', columns === 2 && 'sm:grid-cols-2', columns === 3 && 'sm:grid-cols-2 lg:grid-cols-3', className)}>{children}</VStack>;
}
