"use client";

import CssBaseline from "@mui/material/CssBaseline";
import { ThemeProvider } from "@mui/material/styles";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createNovaMuiTheme } from "@wandelbots/mui";
import { useEffect, useState } from "react";
import { env as runtimeEnv } from "@/runtimeEnv.ts";

const queryClient = new QueryClient();

// The theme of the design system: colors, fonts and the look of all MUI parts
const theme = createNovaMuiTheme();

/**
 * Marks a transition from server to browser rendering.
 * Children will only be rendered once mounted in the browser.
 */
export function ClientLayout({
  env,
  children,
}: Readonly<{
  env: Record<string, string | undefined>;
  children: React.ReactNode;
}>) {
  const [isBrowser, setIsBrowser] = useState(false);

  useEffect(() => {
    if (!isBrowser) {
      setIsBrowser(true);
      Object.assign(runtimeEnv, env);
    }
  }, [isBrowser, env]);

  return (
    <ThemeProvider theme={theme}>
      <CssBaseline enableColorScheme />
      <QueryClientProvider client={queryClient}>
        {isBrowser ? children : null}
      </QueryClientProvider>
    </ThemeProvider>
  );
}
