"use client";

import { LoadingCover } from "@wandelbots/wandelbots-js-react-components/core";
import { StartPage } from "@/components/StartPage.tsx";
import { useAvailableControllers } from "@/hooks/useAvailableControllers.ts";

export const NovaAppMain = () => {
  // Find controllers available on the NOVA OS instance
  const { controllers, error } = useAvailableControllers();

  if (!controllers) {
    return <LoadingCover message="Loading robots" error={error} />;
  }

  // Replace the start page with your app here
  return <StartPage controller={controllers[0]} />;
};
