# Next.js NOVA app template

This template is the start of a robot app that runs on [Wandelbots NOVA](https://docs.wandelbots.com/). It has:

- [Next.js](https://nextjs.org/) with the App Router, React and TypeScript
- The [Wandelbots design system](https://wandelbotsgmbh.github.io/nova-design-system/) on top of MUI: theme, fonts, icons and parts
- [Robot components](https://wandelbotsgmbh.github.io/wandelbots-js-react-components/), for example to jog a robot or to show it in 3D
- [nova-js](https://github.com/wandelbotsgmbh/nova-js), the client for the NOVA API
- Biome (format and lint), Vitest (tests) and a Dockerfile for NOVA

You can generate a new project with the [NOVA CLI](https://github.com/wandelbotsgmbh/nova-cli) by running `nova app create myapp -g nextjs_app`.

## Setup

Install [Node.js](https://nodejs.org/) 22.13 or newer and [pnpm](https://pnpm.io/installation), then the packages:

```bash
pnpm install
```

## Connect to a NOVA instance

The instance, the cell and the access token are in `.env.local`. Git ignores this file. `nova app create` fills it for the instance configured then (`nova config view`).

- When the token expired (portal tokens last 24h, the app keeps loading), run `nova app update-env`: it refreshes `NOVA_DEV_ACCESS_TOKEN` and keeps your other values. Then reload the page.
- After switching the instance (`nova instance select`) or the cell (`nova config set cellname`), run `nova app update-env --reset`, and restart the dev server.

To set them by hand:

```bash
NOVA_DEV_INSTANCE_URL=https://my.instance.wandelbots.io
NOVA_DEV_ACCESS_TOKEN="..."
CELL_ID=cell
```

An instance without a login needs no token.

## Run the app

```bash
pnpm dev
```

Open [http://localhost:3000](http://localhost:3000). The start page shows the live data of the first robot in the cell. Replace it with your app in `src/app/NovaAppMain.tsx`.

## Colors, fonts and icons

They come from the design system:

- Parts: `@wandelbots/mui`, for example `AdornedSelect` for a dropdown. `pnpm lint` reports a part or an icon of MUI that the design system replaces.
- Values: `@wandelbots/design-tokens`
- Icons: `@wandelbots/icons`

A color that only your app has, such as the brand color of a customer, belongs in `src/appColors.ts`.

## Checks

```bash
pnpm checks # format, lint, types, unused code and tests
pnpm build
```

## Install the app on a NOVA instance

With the NOVA CLI and a [container registry](https://github.com/wandelbotsgmbh/nova-cli#container-registry):

```bash
nova app install .
```
