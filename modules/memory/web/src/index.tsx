import { Button } from '@astryxdesign/core/Button';
import { Card } from '@astryxdesign/core/Card';
import { DialogHeader } from '@astryxdesign/core/Dialog';
import { Drawer } from '@astryxdesign/core/Drawer';
import { Icon } from '@astryxdesign/core/Icon';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { Heading } from '@astryxdesign/core/Text';
import { BookOpen, Pencil, Plus } from '@gravity-ui/icons';
import { api, EmptyBlock, ErrorBlock, fmtRelative, LoadingBlock, newKey, PageHeader, PageTabs, StatusChip, TextAreaInput, TextInput, useAction, useLoad, t } from '@ui';
import { useState } from 'react';

type Entry = {
  entryId: string; version: number; title: string; body: string; bodyHash: string; language: string; tags: string[]; priority: number; state: string; updatedAt: string;
  description: string; maximumBytes: number; readonly: boolean; source: string; autoUpdateEnabled: boolean; fileRef: unknown;
};

// 记忆就是用户写的纯文本：所有启用的条目都会原样注入每次 AI 调用（问答、翻译、索引、发布时的路径和摘要），不分任务、不分语言。
const maxBytes = 65536;
const bytesOf = (text: string) => new TextEncoder().encode(text).length;
const titleOf = (title: string, body: string) => title.trim() || body.trim().split('\n')[0].slice(0, 60) || t('记忆');

async function sha256(text: string): Promise<string> {
  const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(text));
  return Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, '0')).join('');
}

export default function MemoryPage() {
  const [state, setState] = useState<'active' | 'archived'>('active');
  const entries = useLoad((signal) => api<{ entries: Entry[] }>(`/v1/entries?state=${state}&limit=100`, { signal }).then((result) => result.entries), [state]);
  const [editing, setEditing] = useState<Entry | 'new' | null>(null);
  const { busy, run } = useAction();

  const toggleArchive = (entry: Entry) => run(async () => {
    const idempotencyKey = newKey();
    await api(`/v1/entries/${entry.entryId}/${entry.state === 'active' ? 'archive' : 'restore'}`, { method: 'POST', idempotencyKey, body: { entryId: entry.entryId, expectedVersion: entry.version, idempotencyKey } });
    entries.reload();
  }, entry.state === 'active' ? t('已归档') : t('已恢复'));

  const listContent = entries.error ? <ErrorBlock error={entries.error} onRetry={entries.reload} /> : !entries.data ? <LoadingBlock lines={4} /> : !entries.data.length ? (
    <EmptyBlock
      icon={<BookOpen />}
      title={state === 'active' ? t('还没有记忆') : t('没有归档的记忆')}
      description={state === 'active' ? t('比如“产品名统一写作 Nice Wiki”“回答保持简洁、先给结论”。') : undefined}
      action={state === 'active' ? <Button icon={<Icon icon={Plus} />} label={t('新建记忆')} size="sm" variant="primary" onClick={() => setEditing('new')} /> : undefined}
    />
  ) : (
    <div className="grid gap-4 md:grid-cols-2">
      {[...entries.data].sort((a, b) => b.updatedAt.localeCompare(a.updatedAt)).map((entry) => (
        <Card key={entry.entryId} padding={5}>
          <VStack gap={3}>
            <Heading level={3} accessibilityLevel={2} className="truncate">{entry.title}</Heading>
            <p className="line-clamp-6 whitespace-pre-wrap rounded-xl bg-surface-secondary px-3 py-2 text-sm leading-6 text-foreground/80">{entry.body}</p>
            <div className="flex flex-wrap items-center gap-1.5">
              {entry.readonly && <StatusChip tone="warning">{t('只读')}</StatusChip>}
              <span className="ms-auto text-xs text-muted">{t('更新于 {0}', fmtRelative(entry.updatedAt))}</span>
            </div>
            <HStack gap={2}>
              {!entry.readonly && entry.state === 'active' && <Button icon={<Icon icon={Pencil} />} label={t('编辑')} size="sm" variant="secondary" onClick={() => setEditing(entry)} />}
              <Button isDisabled={busy} label={entry.state === 'active' ? t('归档') : t('恢复')} size="sm" variant="ghost" onClick={() => void toggleArchive(entry)} />
            </HStack>
          </VStack>
        </Card>
      ))}
    </div>
  );

  return (
    <VStack gap={6}>
      <PageHeader
        title={t('长期记忆')}
        description={t('写给 AI 的背景知识和要求，纯文本即可。所有使用中的记忆都会原样放进 AI 调用（问答、知识索引等）的最前面；修改不会调用模型。')}
        actions={<Button icon={<Icon icon={Plus} />} label={t('新建记忆')} variant="primary" onClick={() => setEditing('new')} />}
      />
      <PageTabs
        label={t('记忆状态')}
        value={state}
        onChange={(next) => setState(next as 'active' | 'archived')}
        tabs={[
          { id: 'active', label: t('使用中'), content: listContent },
          { id: 'archived', label: t('已归档'), content: listContent },
        ]}
      />
      {editing && (
        <EntryDrawer
          entry={editing === 'new' ? null : editing}
          onClose={() => setEditing(null)}
          onSaved={() => { setEditing(null); entries.reload(); }}
        />
      )}
    </VStack>
  );
}

function EntryDrawer({ entry, onClose, onSaved }: { entry: Entry | null; onClose: () => void; onSaved: () => void }) {
  const [form, setForm] = useState({ title: entry?.title ?? '', body: entry?.body ?? '' });
  const { busy, run } = useAction();
  const size = bytesOf(form.body);

  const save = async () => {
    const saved = await run(async () => {
      const title = titleOf(form.title, form.body);
      const bodyHash = await sha256(form.body);
      const idempotencyKey = newKey();
      const now = new Date().toISOString().replace(/\.\d+Z$/, 'Z');
      if (entry) {
        await api(`/v1/entries/${entry.entryId}`, { method: 'PUT', idempotencyKey, body: { expectedVersion: entry.version, idempotencyKey, entry: { ...entry, title, description: title, body: form.body, bodyHash, maximumBytes: Math.max(entry.maximumBytes, maxBytes), updatedAt: now } } });
      } else {
        await api('/v1/entries', {
          method: 'POST', idempotencyKey, body: {
            idempotencyKey, entry: {
              entryId: newKey(), version: 0, title, body: form.body, bodyHash, language: 'und', tags: [], priority: 50, state: 'active', updatedAt: now,
              description: title, maximumBytes: maxBytes, readonly: false, source: 'manual', autoUpdateEnabled: false,
              fileRef: { owner: 'memory', objectId: newKey(), version: 1, sha256: bodyHash, byteSize: bytesOf(form.body), mediaType: 'text/markdown' },
            },
          },
        });
      }
      return true;
    }, t('已保存'));
    if (saved) onSaved();
  };

  return (
    <Drawer isOpen label={entry ? t('编辑记忆') : t('新建记忆')} padding={5} width={560} onOpenChange={(open) => { if (!open) onClose(); }}>
      <form className="flex min-h-0 flex-1 flex-col" onSubmit={(event) => { event.preventDefault(); if (size <= maxBytes && form.body.trim()) void save(); }}>
        <VStack gap={4}>
          <DialogHeader className="p-0" hasDivider={false} title={entry ? t('编辑记忆') : t('新建记忆')} onOpenChange={(open) => { if (!open) onClose(); }} />
          <TextInput description={t('可以不填，默认取正文第一行。')} label={t('标题')} maxLength={200} value={form.title} onChange={(title) => setForm({ ...form, title })} />
          <TextAreaInput
            isRequired
            description={t('写给 AI 的内容，纯文本即可，例如产品事实、术语、回答语气和禁忌。')}
            error={size > maxBytes ? t('超出 {0} 字节，请精简', size - maxBytes) : null}
            label={t('正文')}
            rows={16}
            value={form.body}
            onChange={(body) => setForm({ ...form, body })}
          />
          <HStack gap={2} hAlign="end">
            <Button label={t('取消')} variant="ghost" onClick={onClose} />
            <Button isDisabled={size > maxBytes || !form.body.trim()} isLoading={busy} label={t('保存')} type="submit" variant="primary" />
          </HStack>
        </VStack>
      </form>
    </Drawer>
  );
}
