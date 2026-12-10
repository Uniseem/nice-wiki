// The wiki-admin theme. `astryx experimental theme editor` wrote this file once and never changes it again.
// The checked settings live in wiki-admin.settings.json and the generated wiki-admin.settings.ts;
// change them with `astryx experimental theme editor set wiki-admin ...`. Add your own changes below: they win over the settings.
import {defineTheme} from '@astryxdesign/core/theme';
import {wikiAdminSettings} from './wiki-admin.settings';

export const wikiAdminTheme = defineTheme({
  extends: wikiAdminSettings,
  name: 'wiki-admin',
});
