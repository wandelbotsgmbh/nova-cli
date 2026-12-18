# Agent instructions

A NOVA app with Next.js and React. How to run it: [README.md](README.md).

## Design system

- The parts come from `@wandelbots/mui`, the icons from `@wandelbots/icons`, the values from `@wandelbots/design-tokens`.
- When `@wandelbots/mui` has a part, use it: no own part, and no plain MUI part. For example `AdornedSelect` for a dropdown, and `AdornedTextField` for a text field. The list of the parts: https://wandelbotsgmbh.github.io/nova-design-system/llms.txt
- No fixed color, spacing, radius or font in the code. Exception: a color that only this app has, in `src/appColors.ts`.

## Robots

- Every call to NOVA goes through `@wandelbots/nova-js`. Examples: `src/hooks`.
- The parts for robots (jogging, 3D view, safety state) come from `@wandelbots/wandelbots-js-react-components`: the 3D parts from `/3d`, all others from `/core`.
- The robot can be a real one. Before you move a robot or change data on an instance, ask the user.

## Next.js

This version of Next.js is newer than your training data. Read the guide in `node_modules/next/dist/docs/` before you write Next.js code.

## Checks

Run `pnpm checks` (format, lint, types, unused code, tests) and `pnpm build`. Look at each visible change in a browser.
