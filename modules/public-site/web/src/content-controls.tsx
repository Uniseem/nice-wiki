import {
  Button, Card, CardHeader, Caption1, Dialog, DialogBody, DialogSurface, DialogTitle, DialogTrigger, Text, Tooltip, makeStyles, tokens,
} from '@fluentui/react-components';
import { ArrowUpRegular, CheckmarkRegular, ChevronDownRegular, ChevronUpRegular, CopyRegular, DismissRegular, LinkRegular, PlayRegular, ZoomInRegular } from '@fluentui/react-icons';
import { useEffect, useLayoutEffect, useState, type ReactElement } from 'react';
import { createPortal } from 'react-dom';
import type { Translate } from './islands';

// 正文里的小控件（代码复制、长代码展开、图片放大、标题锚点、视频播放）和“回到顶部”都用 Fluent 2 原生按钮：
// 每次换页后扫描服务端输出的正文，在对应位置放一个挂载点，由 React 通过 portal 渲染。

const useStyles = makeStyles({
  copy: { position: 'absolute', insetInlineEnd: tokens.spacingHorizontalM, top: tokens.spacingVerticalM, zIndex: 1 },
  toggle: { marginTop: tokens.spacingVerticalS },
  zoom: { position: 'absolute', insetInlineEnd: tokens.spacingHorizontalS, top: tokens.spacingVerticalS },
  anchor: { marginInlineStart: tokens.spacingHorizontalXS, verticalAlign: 'middle', color: tokens.colorNeutralForeground3 },
  lightbox: { width: 'min(72rem, 94vw)', maxWidth: '94vw' },
  lightboxImage: { display: 'block', width: '100%', maxHeight: '74dvh', objectFit: 'contain' },
  lightboxHead: { display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: tokens.spacingHorizontalM },
  toTop: { position: 'fixed', zIndex: 30, insetInlineStart: tokens.spacingHorizontalL, bottom: `max(${tokens.spacingVerticalL}, env(safe-area-inset-bottom))`, boxShadow: tokens.shadow8 },
  frame: { display: 'block', width: '100%', aspectRatio: '16 / 9', border: 0 },
  cardLink: { display: 'block', height: '100%', color: 'inherit', textDecorationLine: 'none', borderRadius: tokens.borderRadiusMedium },
  card: { height: '100%' },
});

type Control =
  | { kind: 'copy'; host: HTMLElement; block: HTMLElement }
  | { kind: 'toggle'; host: HTMLElement; block: HTMLElement }
  | { kind: 'zoom'; host: HTMLElement; image: HTMLImageElement }
  | { kind: 'anchor'; host: HTMLElement; id: string }
  | { kind: 'embed'; host: HTMLElement; src: string; title: string; label: string }
  | { kind: 'button'; host: HTMLElement; href: string; label: string; primary: boolean }
  | { kind: 'card'; host: HTMLElement; href: string; title: string; text: string };

function hostFor(parent: Element, mode: 'append' | 'replace' = 'append', target?: Element) {
  const host = document.createElement('span');
  host.dataset.control = '';
  if (mode === 'replace' && target) target.replaceWith(host);
  else parent.append(host);
  return host;
}

// 扫描正文：已经放过挂载点的元素跳过（同一页重复扫描不会重复添加）。
function scan(): Control[] {
  const out: Control[] = [];
  const content = document.getElementById('nw-content');
  if (content) {
    content.querySelectorAll<HTMLElement>('.code-block').forEach((block) => {
      if (block.dataset.controls) return;
      block.dataset.controls = '';
      out.push({ kind: 'copy', host: hostFor(block), block });
      if ((block.querySelector('pre')?.textContent?.split('\n').length ?? 0) >= 18) {
        block.setAttribute('data-compact', '');
        out.push({ kind: 'toggle', host: hostFor(block), block });
      }
    });
    content.querySelectorAll<HTMLImageElement>('figure > img').forEach((image) => {
      // 按钮贴着图片右上角：图片包一层和图片一样宽的框，显示宽度挪到框上。
      const frame = document.createElement('span');
      frame.className = 'nw-zoomable';
      frame.style.maxWidth = image.style.maxWidth || '100%';
      image.style.maxWidth = '100%';
      image.replaceWith(frame);
      frame.append(image);
      out.push({ kind: 'zoom', host: hostFor(frame), image });
    });
    content.querySelectorAll<HTMLElement>(':is(h2, h3, h4)[id]').forEach((heading) => {
      if (heading.querySelector('[data-control]')) return;
      out.push({ kind: 'anchor', host: hostFor(heading), id: heading.id });
    });
    content.querySelectorAll<HTMLButtonElement>('button[data-embed]').forEach((button) => {
      out.push({ kind: 'embed', host: hostFor(button, 'replace', button), src: button.dataset.embed ?? '', title: button.dataset.title ?? '', label: button.textContent ?? '' });
    });
  }
  // 自定义首页、状态页上的按钮和卡片：服务端输出普通链接，这里换成 Fluent Button / Card。
  document.querySelectorAll<HTMLAnchorElement>('a[data-fl-button]').forEach((link) => {
    out.push({ kind: 'button', host: hostFor(link, 'replace', link), href: link.href, label: link.textContent ?? '', primary: link.dataset.flButton !== 'outline' });
  });
  document.querySelectorAll<HTMLAnchorElement>('a[data-fl-card]').forEach((link) => {
    out.push({ kind: 'card', host: hostFor(link, 'replace', link), href: link.href, title: link.querySelector('strong')?.textContent ?? '', text: link.querySelector('span')?.textContent ?? '' });
  });
  return out;
}

function useCopied(): [boolean, (text: string) => void] {
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), 1800);
    return () => window.clearTimeout(timer);
  }, [copied]);
  return [copied, (text) => { void navigator.clipboard?.writeText(text).then(() => setCopied(true)).catch(() => {}); }];
}

function IconButton({ label, icon, className, onClick, href }: { label: string; icon: ReactElement; className?: string; onClick?: () => void; href?: string }) {
  const button = href
    ? <Button as="a" href={href} appearance="transparent" size="small" icon={icon} aria-label={label} className={className} onClick={onClick} />
    : <Button appearance="subtle" size="small" icon={icon} aria-label={label} className={className} onClick={onClick} />;
  return <Tooltip content={label} relationship="label" withArrow>{button}</Tooltip>;
}

function CopyCode({ block, t }: { block: HTMLElement; t: Translate }) {
  const styles = useStyles();
  const [copied, copy] = useCopied();
  return <IconButton className={styles.copy} label={copied ? t('已复制') : t('复制代码')} icon={copied ? <CheckmarkRegular /> : <CopyRegular />}
    onClick={() => copy(block.querySelector('pre')?.innerText ?? '')} />;
}

function ToggleCode({ block, t }: { block: HTMLElement; t: Translate }) {
  const styles = useStyles();
  const [expanded, setExpanded] = useState(false);
  useLayoutEffect(() => { block.toggleAttribute('data-compact', !expanded); }, [block, expanded]);
  return (
    <Button appearance="subtle" size="small" className={styles.toggle} aria-expanded={expanded}
      icon={expanded ? <ChevronUpRegular /> : <ChevronDownRegular />} onClick={() => setExpanded(!expanded)}>
      {t(expanded ? '收起代码' : '展开代码')}
    </Button>
  );
}

function Zoom({ image, t }: { image: HTMLImageElement; t: Translate }) {
  const styles = useStyles();
  const [open, setOpen] = useState(false);
  useEffect(() => {
    const show = () => setOpen(true);
    image.addEventListener('click', show);
    return () => image.removeEventListener('click', show);
  }, [image]);
  return (
    <>
      <Button appearance="secondary" size="small" icon={<ZoomInRegular />} className={styles.zoom} onClick={() => setOpen(true)}>{t('放大')}</Button>
      <Dialog open={open} onOpenChange={(_, data) => setOpen(data.open)}>
        <DialogSurface className={styles.lightbox} aria-label={image.alt || t('放大')}>
          <DialogBody>
            <DialogTitle action={<DialogTrigger action="close"><Button appearance="subtle" aria-label={t('关闭')} icon={<DismissRegular />} /></DialogTrigger>}>
              {image.alt || ''}
            </DialogTitle>
            <img className={styles.lightboxImage} src={image.currentSrc || image.src} alt={image.alt} />
          </DialogBody>
        </DialogSurface>
      </Dialog>
    </>
  );
}

// 标题旁的锚点：点击定位到该节并把完整链接复制进剪贴板。
function Anchor({ id, t }: { id: string; t: Translate }) {
  const styles = useStyles();
  const [copied, copy] = useCopied();
  return <IconButton className={styles.anchor} href={`#${id}`} label={copied ? t('已复制') : t('复制链接')} icon={copied ? <CheckmarkRegular /> : <LinkRegular />}
    onClick={() => copy(new URL(`#${id}`, location.href).toString())} />;
}

// 平台视频：点击后才加载第三方播放器。
function Embed({ src, title, label, host, t }: { src: string; title: string; label: string; host: HTMLElement; t: Translate }) {
  const styles = useStyles();
  const [playing, setPlaying] = useState(false);
  if (playing) return <iframe className={styles.frame} src={src} title={title || t('视频播放器')} allowFullScreen referrerPolicy="no-referrer" sandbox="allow-scripts allow-same-origin allow-presentation" />;
  return <Button appearance="secondary" size="small" icon={<PlayRegular />} onClick={() => { host.closest('figure')?.querySelector('img')?.remove(); setPlaying(true); }}>{label}</Button>;
}

function LinkCard({ href, title, text }: { href: string; title: string; text: string }) {
  const styles = useStyles();
  return (
    <a href={href} className={styles.cardLink}>
      <Card appearance="outline" className={styles.card}>
        <CardHeader header={<Text weight="semibold">{title}</Text>} description={text ? <Caption1>{text}</Caption1> : undefined} />
      </Card>
    </a>
  );
}

export function ContentControls({ page, t }: { page: unknown; t: Translate }) {
  const [controls, setControls] = useState<Control[]>([]);
  // 换页（page 变化）后重新扫描；旧正文已被替换，旧的挂载点随之丢弃。
  useLayoutEffect(() => {
    setControls((current) => [...current.filter((control) => control.host.isConnected), ...scan()]);
  }, [page]);
  return (
    <>
      {controls.map((control, index) => createPortal((() => {
        switch (control.kind) {
          case 'copy': return <CopyCode block={control.block} t={t} />;
          case 'toggle': return <ToggleCode block={control.block} t={t} />;
          case 'zoom': return <Zoom image={control.image} t={t} />;
          case 'anchor': return <Anchor id={control.id} t={t} />;
          case 'embed': return <Embed host={control.host} label={control.label} src={control.src} title={control.title} t={t} />;
          case 'button': return <Button as="a" href={control.href} appearance={control.primary ? 'primary' : 'outline'}>{control.label}</Button>;
          case 'card': return <LinkCard href={control.href} text={control.text} title={control.title} />;
        }
      })(), control.host, `${control.kind}-${index}`))}
    </>
  );
}

// 长文读到下面时，左下角给一个“回到顶部”（右下角留给 AI 问答）；只在正文页、滚过两屏后出现，页脚露出来后收起，不压住版权行。
export function ToTop({ t }: { t: Translate }) {
  const styles = useStyles();
  const [shown, setShown] = useState(false);
  useEffect(() => {
    let frame = 0;
    const update = () => {
      frame = 0;
      const footer = document.querySelector('.nw-site-footer');
      const footerShown = !!footer && footer.getBoundingClientRect().top < window.innerHeight;
      setShown(!!document.getElementById('nw-content') && window.scrollY >= window.innerHeight * 2 && !footerShown);
    };
    const schedule = () => { frame ||= requestAnimationFrame(update); };
    addEventListener('scroll', schedule, { passive: true });
    return () => { removeEventListener('scroll', schedule); cancelAnimationFrame(frame); };
  }, []);
  if (!shown) return null;
  return (
    <Tooltip content={t('回到顶部')} relationship="label">
      <Button className={styles.toTop} shape="circular" icon={<ArrowUpRegular />} onClick={() => {
        window.scrollTo({ top: 0, behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'instant' : 'smooth' });
        document.querySelector<HTMLElement>('#nw-main h1')?.focus({ preventScroll: true });
      }} />
    </Tooltip>
  );
}
