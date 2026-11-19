import { execFileSync } from "node:child_process";
import { cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, join, resolve } from "node:path";

if (!existsSync(".next/BUILD_ID")) throw new Error("请先在本机运行 pnpm build");
const version = JSON.parse(readFileSync("package.json", "utf8")).version;
const staging = mkdtempSync(join(tmpdir(), "nice-wiki-release-"));
const destination = resolve(process.argv[2] || "dist/nice-wiki-" + version + ".tar.gz");
const files = [
  ".env.example", ".gitignore", ".node-version", ".python-version", "AGENTS.md", "PLAN.md", "PUSH-LOG.md",
  "README.md", "STATUS.md", "docs", "package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "requirements.in",
  "requirements.txt", "next.config.ts", "next-env.d.ts", "tsconfig.json", "src", "scripts", "vendor", ".next",
];
try {
  const project = join(staging, "nice-wiki");
  mkdirSync(project);
  for (const item of files) cpSync(item, join(project, item), { recursive: true, verbatimSymlinks: true, filter: (path) => {
    const name = basename(path);
    return !["__pycache__", ".DS_Store", "cache", "trace", "trace-build", "diagnostics"].includes(name) && !path.startsWith(".next/dev") &&
      !name.endsWith(".pyc") && !name.endsWith(".nft.json");
  } });
  mkdirSync(resolve(destination, ".."), { recursive: true });
  execFileSync("tar", ["-czf", destination, "-C", staging, "nice-wiki"], {
    stdio: "inherit", env: { ...process.env, COPYFILE_DISABLE: "1" },
  });
  console.log("发布包", destination);
} finally {
  rmSync(staging, { force: true, recursive: true });
}
