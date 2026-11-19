import type { NextConfig } from "next";

const config: NextConfig = {
  agentRules: false,
  poweredByHeader: false,
  serverExternalPackages: ["sqlite-vec", "@node-rs/argon2"],
  outputFileTracingExcludes: { "/*": ["./openrouter-key.txt", "./.env*", "./.data/**", "./.local/**", "./.venv/**"] },
};

export default config;
