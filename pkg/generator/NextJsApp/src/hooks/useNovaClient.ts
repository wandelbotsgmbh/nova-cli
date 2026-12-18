import { Nova } from "@wandelbots/nova-js/v2";
import { env } from "@/runtimeEnv.ts";

let nova: Nova | null = null;

export function getCellId() {
  return env.CELL_ID || "cell";
}

function getNovaApiGatewayUrl() {
  if (typeof window === "undefined") {
    // On prod backend: access the API via the cluster-relative URL
    return process.env.NOVA_API || "";
  }

  // In prod frontend: access the API via the instance URL we are deployed on.
  // In local dev: the dev server forwards the calls to the dev instance, see
  // the rewrites in next.config.ts.
  return window.location.origin;
}

export const useNovaClient = () => {
  if (!nova) {
    nova = new Nova({
      instanceUrl: getNovaApiGatewayUrl(),
      accessToken: env.NOVA_DEV_ACCESS_TOKEN || "",
      baseOptions: {
        // Time out after 30 seconds
        timeout: 30000,
      },
    });
  }

  return nova;
};
