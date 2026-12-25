const PATHS = {
  search: "M8.500 14a5.500 5.500 0 1 0 0-11 5.500 5.500 0 0 0 0 11zM12.500 12.500 17 17",
  changes: "M2.500 10h3l2-6 4 12 2.500-6h3.500",
  vrf: "M10 2.500 17 6l-7 3.500L3 6zM3 10l7 3.500L17 10M3 14l7 3.500L17 14",
  target: "M3 4.500V10l7 7 6.500-6.500L9.500 3.500H4a1 1 0 0 0-1 1zM6.700 7.200v.1",
  network:
    "M10 6.500v3.500M10 10 5 13.500M10 10l5 3.500M10 6.500a2 2 0 1 0 0-4 2 2 0 0 0 0 4zM4 17.500a2 2 0 1 0 0-4 2 2 0 0 0 0 4zM16 17.500a2 2 0 1 0 0-4 2 2 0 0 0 0 4z",
  chart: "M3 3v14h14M6.500 13.500v-3M10 13.500V6.500M13.500 13.500V9",
  warning: "M10 3 18 16.500H2zM10 8v4M10 14.300v.1",
  bell: "M5 13.500V9a5 5 0 0 1 10 0v4.500l1.500 1.500h-13zM8.500 17.500h3",
  code: "M7 5.500 2.500 10 7 14.500M13 5.500 17.500 10 13 14.500",
  person:
    "M10 10a3.500 3.500 0 1 0 0-7 3.500 3.500 0 0 0 0 7zM3.500 17.500c.6-3.500 3.200-5 6.500-5s5.900 1.500 6.500 5",
  plug: "M7 2.500V7M13 2.500V7M4.500 7h11v2.500a5.500 5.500 0 0 1-11 0zM10 15v3",
  gauge: "M3 14a7 7 0 1 1 14 0M10 14l3.500-5M3 14h2M15 14h2",
  globe: "M10 3a7 7 0 1 0 0 14 7 7 0 0 0 0-14M3 10h14M10 3c2.500 2 2.500 12 0 14M10 3c-2.500 2-2.500 12 0 14",
  tag: "M3 5.500h14v9H3zM6 9h4M6 11.500h8",
  egress: "M3 5h4l5 5h5M3 15h4l5-5M14 7l3 3-3 3",
  clock: "M10 17.500a7.500 7.500 0 1 0 0-15 7.500 7.500 0 0 0 0 15zM10 5.500V10l3 2",
  menu: "M3 5.500h14M3 10h14M3 14.500h14",
  close: "M5 5l10 10M15 5 5 15",
  down: "M5.500 8 10 12.500 14.500 8",
  leave: "M8 3H4.500a1 1 0 0 0-1 1v12a1 1 0 0 0 1 1H8M12.500 6.500 16.500 10l-4 3.500M16.500 10H8",
} as const;
export type IconName = keyof typeof PATHS;

/** A line icon. The text beside it, or the label of its control, says what it means. */
export const Icon = ({ name }: { name: IconName }) => (
  <svg className="icon" viewBox="0 0 20 20" width="20" height="20" aria-hidden="true">
    <path d={PATHS[name]} />
  </svg>
);
