// 组件自带的少量文字（关闭、清除等）和时间格式由宿主注入：后台用界面语言的 t 与格式器，公开站用服务端下发的界面文字。
// 组件库本身不依赖后台的译文模块，公开站打包时不会带进后台的语言包。

type Value = string | number | Date;
type Formats = { relative: (value: Value) => string; date: (value: Value) => string; time: (value: Value) => string; dateTime: (value: Value) => string };

const intl = (options: Intl.DateTimeFormatOptions) => (value: Value) => new Intl.DateTimeFormat(document.documentElement.lang || undefined, options).format(new Date(value));
let translate = (source: string) => source;
let formats: Formats = {
  relative: intl({ year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }),
  date: intl({ year: 'numeric', month: '2-digit', day: '2-digit' }),
  time: intl({ hour: '2-digit', minute: '2-digit' }),
  dateTime: intl({ year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }),
};

export function configureKit(options: { translate?: (source: string) => string; formats?: Formats }) {
  if (options.translate) translate = options.translate;
  if (options.formats) formats = options.formats;
}

export const kt = (source: string) => translate(source);
export const kitFormats = () => formats;
