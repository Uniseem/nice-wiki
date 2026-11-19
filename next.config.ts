import type { NextConfig } from "next";

const config: NextConfig = {
  agentRules: false,
  poweredByHeader: false,
  serverExternalPackages: ["sqlite-vec", "@node-rs/argon2"],
};

export default config;
