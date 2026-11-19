import { spawnSync } from "node:child_process";
import { db } from "../src/server/db";
import { modelKey, python } from "../src/server/config";

const sqlite = db().prepare("SELECT sqlite_version() AS version, vec_version() AS vector, sqlite_compileoption_used('ENABLE_FTS5') AS fts").get()!;
if (sqlite.fts !== 1 || !sqlite.vector) throw new Error("SQLite 缺少 FTS5 或 sqlite-vec");
const parser = spawnSync(python, ["-c", "import pypdfium2,pydantic,pandas,markitdown,docx,rapidocr,openpyxl; print('PDF、Office 与 OCR 依赖可加载')"],
  { encoding: "utf8", timeout: 20000 });
if (parser.status !== 0) throw new Error("无法加载本地 Python 解析依赖，请运行 uv pip sync requirements.txt");
console.log("SQLite", sqlite.version, "sqlite-vec", sqlite.vector, "FTS5 可用");
console.log(parser.stdout.trim());
console.log(modelKey() ? "模型凭据已配置" : "模型凭据待配置");
