/** Works on colors written as #rrggbb. */

const parts = (c: string): [number, number, number] => [
  parseInt(c.slice(1, 3), 16),
  parseInt(c.slice(3, 5), 16),
  parseInt(c.slice(5, 7), 16),
];
const hex = (rgb: number[]): string =>
  `#${rgb
    .map((v) =>
      Math.round(Math.min(255, Math.max(0, v)))
        .toString(16)
        .padStart(2, "0"),
    )
    .join("")}`;

function luminance(c: string): number {
  const [r, g, b] = parts(c).map((v) => {
    const x = v / 255;
    return x <= 0.04045 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4;
  }) as [number, number, number];
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

/** The contrast of WCAG, from 1 to 21. Text needs 4.5. */
export function contrast(a: string, b: string): number {
  const [x, y] = [luminance(a), luminance(b)];
  return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
}

/** Does what color-mix(in srgb, a share, b) does in a stylesheet. */
export function mix(a: string, b: string, share: number): string {
  const [x, y] = [parts(a), parts(b)];
  return hex(x.map((v, i) => v * share + (y[i] ?? 0) * (1 - share)));
}

/** Black or white, whichever can be read better on a color. */
export const inkOn = (color: string): "#000000" | "#ffffff" =>
  contrast("#000000", color) > contrast("#ffffff", color) ? "#000000" : "#ffffff";

/** The nearest color with the same hue that passes, by going lighter and darker in small steps. */
export function nearest(color: string, passes: (c: string) => boolean): string | undefined {
  if (passes(color)) return color;
  for (let step = 1; step <= 100; step++)
    for (const end of ["#000000", "#ffffff"]) {
      const c = mix(end, color, step / 100);
      if (passes(c)) return c;
    }
  return undefined;
}

export const readable = (color: string, on: string, least = 4.5): string =>
  nearest(color, (c) => contrast(c, on) >= least) ?? inkOn(on);
