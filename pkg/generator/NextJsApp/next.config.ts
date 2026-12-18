import { parseNovaInstanceUrl } from "@wandelbots/nova-js";
import type { NextConfig } from "next";

const nextConfig: NextConfig = {
  output: "standalone",

  // `next dev` writes no rules of its own into AGENTS.md, and asks no AI agent
  // to update Next.js
  agentRules: false,
  experimental: { agentUpgrade: false },

  // Workaround for hosting under a subpath as required for
  // deployment on NOVA OS cells
  //
  // This is needed with nextjs as the config file is only evaluated at
  // build time, but the base path on NOVA is set by a runtime environment
  // variable. See scripts/entrypoint.sh for how this is handled
  //
  // https://github.com/vercel/next.js/discussions/16059
  basePath:
    process.env.NODE_ENV === "production"
      ? "/__REPLACE_ME_BASE_PATH__"
      : process.env.BASE_PATH || "",

  // Little dev niceness thing, redirect from / to base path
  redirects() {
    return process.env.NODE_ENV === "development" && process.env.BASE_PATH
      ? [
          {
            source: "/",
            destination: process.env.BASE_PATH,
            basePath: false,
            permanent: false,
          },
        ]
      : [];
  },

  // In development, the browser sends its NOVA calls to the dev server, which
  // forwards them to the instance, the WebSockets too. A cloud instance does
  // not accept all calls directly from a browser. After a change of the
  // instance, restart the dev server.
  async rewrites() {
    const instanceUrl = process.env.NOVA_DEV_INSTANCE_URL;
    return process.env.NODE_ENV === "development" && instanceUrl
      ? {
          fallback: [
            {
              source: "/api/:path*",
              destination: `${parseNovaInstanceUrl(instanceUrl).origin}/api/:path*`,
              basePath: false,
            },
          ],
        }
      : [];
  },

  typescript: {
    // Type errors should be checked as a separate build step to nextjs
    // using `pnpm run tsc`
    ignoreBuildErrors: true,
  },
};

export default nextConfig;
