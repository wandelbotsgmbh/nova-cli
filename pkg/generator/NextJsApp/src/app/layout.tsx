import { AppRouterCacheProvider } from "@mui/material-nextjs/v16-appRouter";
import type { Metadata } from "next";
import { getExposedRuntimeEnv } from "@/runtimeEnv.ts";
import { ClientLayout } from "./ClientLayout.tsx";
import "@wandelbots/design-tokens/css";
import "@wandelbots/fonts/css";

export const dynamic = "force-dynamic";

export const metadata: Metadata = {
  title: "NOVA app",
};

export default function RootLayout({
  children,
}: Readonly<{
  children: React.ReactNode;
}>) {
  return (
    <html lang="en">
      <body>
        <AppRouterCacheProvider>
          <ClientLayout env={getExposedRuntimeEnv()}>{children}</ClientLayout>
        </AppRouterCacheProvider>
      </body>
    </html>
  );
}
