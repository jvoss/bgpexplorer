/** What routers print beside the best path: valid, and best. */
export const Logo = ({ size = 26 }: { size?: number }) => (
  <svg className="logo" viewBox="0 0 48 48" width={size} height={size} aria-hidden="true">
    <path d="M15 14V34M6.300 19 23.700 29M6.300 29 23.700 19" />
    <path d="M31 12.500 42 24 31 35.500" />
  </svg>
);
