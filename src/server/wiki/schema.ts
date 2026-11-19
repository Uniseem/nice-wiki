import { z } from "zod";

const text = z.string().max(10000);
const label = z.string().trim().min(1).max(160);
const reference = z.string().trim().min(1).max(200);
export const slugSchema = z.string().trim().min(1).max(100).regex(/^[\p{L}\p{N}]+(?:[-_][\p{L}\p{N}]+)*$/u);
const visibility = z.enum(["owner", "public"]);
const linkSchema = z.object({ label, page: reference });
export const blockSchema = z.discriminatedUnion("kind", [
  z.object({ kind: z.literal("markdown"), text }),
  z.object({ kind: z.literal("callout"), title: label.optional(), text }),
  z.object({ kind: z.literal("steps"), title: label.optional(), items: z.array(label).min(1).max(30) }),
  z.object({ kind: z.literal("cards"), title: label.optional(), items: z.array(linkSchema.extend({ description: text.optional() })).max(30) }),
  z.object({ kind: z.literal("table"), title: label.optional(), columns: z.array(label).min(1).max(12),
    rows: z.array(z.array(z.string().max(3000)).max(12)).max(32) }),
]);
const layout = z.array(blockSchema).max(30);
const navigation = z.array(linkSchema.extend({ children: z.array(linkSchema).max(12).optional() })).max(30);
export const themeSchema = z.object({
  accent: z.string().regex(/^#[0-9a-f]{6}$/i),
  width: z.enum(["narrow", "standard", "wide"]),
  density: z.enum(["comfortable", "compact"]),
});
export const siteConfigSchema = z.object({
  title: label.default("nice-wiki"),
  homepage: layout,
  homepageVisibility: visibility.default("owner"),
  homepageCitations: z.array(z.string().uuid()).max(120).default([]),
  navigation,
  navigationEvidence: z.array(z.string().uuid()).default([]),
  theme: themeSchema,
});
export const pageSchema = z.object({
  slug: slugSchema, title: label, body: z.string().max(100_000),
  layout: layout.default([]), visibility: visibility.default("owner"),
  citations: z.array(z.string().uuid()).max(80).default([]),
});

const operations = z.discriminatedUnion("type", [
  z.object({ type: z.literal("create_page"), page: pageSchema }),
  z.object({ type: z.literal("update_page"), page: reference, changes: pageSchema.partial() }),
  z.object({ type: z.literal("replace_text"), page: reference, find: z.string().min(1).max(10000), replacement: text }),
  z.object({ type: z.literal("archive_page"), page: reference }),
  z.object({ type: z.literal("set_page_layout"), page: reference, blocks: layout }),
  z.object({ type: z.literal("set_homepage"), blocks: layout, title: label.optional(),
    visibility: visibility.optional(), citations: z.array(z.string().uuid()).max(120).optional() }),
  z.object({ type: z.literal("set_navigation"), items: navigation }),
  z.object({ type: z.literal("set_theme"), theme: themeSchema.partial() }),
  z.object({ type: z.literal("restore_site_version"), versionId: reference }),
]);

export const changeSchema = z.object({ summary: z.string().trim().min(1).max(500), ops: z.array(operations).min(1).max(50) });
export type Change = z.infer<typeof changeSchema>;
export const storedPageSchema = pageSchema.extend({ evidence: z.array(z.string().uuid()).default([]) });
export type WikiPage = z.infer<typeof storedPageSchema> & { id: string; revisionId: string | null };
export type SiteConfig = z.infer<typeof siteConfigSchema>;
export type Block = z.infer<typeof blockSchema>;
export type Snapshot = { id: string; config: SiteConfig; pages: WikiPage[] };
