/// <reference types="next/image-types/global" />

declare module "*.css" {
  const content: string;
  export default content;
}

declare module "@wandelbots/design-tokens/css";
declare module "@wandelbots/fonts/css";
