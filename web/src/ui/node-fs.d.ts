// Just enough of node:fs for contrast.test.ts; avoids adding @types/node.
declare module "node:fs" {
  export function readFileSync(path: string, encoding: "utf8"): string;
}
