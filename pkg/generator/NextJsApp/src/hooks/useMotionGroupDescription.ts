import { useQuery } from "@tanstack/react-query";
import { getCellId, useNovaClient } from "./useNovaClient.ts";

/**
 * Queries the description of a motion group: for example its joints, their
 * limits, and the TCPs.
 */
export function useMotionGroupDescription(
  controller: string,
  motionGroup: string,
) {
  const nova = useNovaClient();

  const { data, error } = useQuery({
    queryKey: ["motion-group-description", controller, motionGroup],
    queryFn: () =>
      nova.api.motionGroup.getMotionGroupDescription(
        getCellId(),
        controller,
        motionGroup,
      ),
  });

  return { description: data, error };
}
