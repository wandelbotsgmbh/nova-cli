import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { StartPage } from "./StartPage.tsx";

vi.mock("@/hooks/useControllerState.ts", () => ({
  useControllerState: (controller: string) => ({
    controllerState: {
      mode: "MODE_MONITOR",
      motion_groups: [
        {
          motion_group: `0@${controller}`,
          joint_position: [Math.PI / 2, 250],
        },
      ],
    },
    error: null,
  }),
}));

vi.mock("@/hooks/useMotionGroupDescription.ts", () => ({
  useMotionGroupDescription: () => ({
    description: {
      dh_parameters: [{ type: "REVOLUTE_JOINT" }, { type: "PRISMATIC_JOINT" }],
    },
    error: null,
  }),
}));

afterEach(cleanup);

test("shows an angle in degrees and a linear joint in mm", () => {
  render(<StartPage controller="ur5e" />);
  expect(screen.getByText("0@ur5e")).toBeTruthy();
  expect(screen.getByText("90.0°")).toBeTruthy();
  expect(screen.getByText("250.0 mm")).toBeTruthy();
});

test("offers the settings when the cell has no robots", () => {
  render(<StartPage controller={undefined} />);
  expect(screen.getByText("This cell has no robots")).toBeTruthy();
  expect(
    screen.getByRole("link", { name: "Open settings" }).getAttribute("href"),
  ).toBe("/settings");
});
