/**
 * A border collie, because the protocol is a border gateway and herding routes
 * is its job. One eye is on the present, the yellow one on the past.
 */
export function Mascot({ size = 32, tile = true }: { size?: number; tile?: boolean }) {
  return (
    <svg className="mascot" viewBox="0 0 64 64" width={size} height={size} aria-hidden="true">
      {tile && <rect width="64" height="64" rx="15" fill="#5CC8CF" />}
      <path d="M12.2 11.5c.3-2.3 2.9-3.2 4.6-1.7L30 21 14 35.500c-2.200-6.500-2.900-15.500-1.800-24z" fill="#14222A" />
      <path
        d="M35 20 45.500 9.500c2.300-2.300 6.300-1.600 7.500 1.400l5.200 11.300c.8 1.800-1.200 3.500-2.900 2.500L50 33.500z"
        fill="#14222A"
      />
      <path
        d="M45.300 10.200c2.400-2.400 6.500-1.700 7.700 1.300l5.200 10.700c.8 1.800-1.200 3.500-2.900 2.500-5.200-2.700-8.700-7.300-10-14.500z"
        fill="#37515D"
      />
      <path
        d="M32 15c12 0 19.500 7.500 19.500 18 0 8.500-5 12.500-9 17.500-3 4-5.500 7.500-10.500 7.500s-7.500-3.500-10.500-7.500c-4-5-9-9-9-17.500C12.500 22.500 20 15 32 15z"
        fill="#14222A"
      />
      <path
        d="M32 15c2.600 0 3.900 1.400 4 4l.7 12c.3 5 6.800 8 6.800 14.500C43.500 52 37.500 58 32 58s-11.500-6-11.500-12.500C20.500 39 27 36 27.300 31l.7-12c.1-2.600 1.400-4 4-4z"
        fill="#fff"
      />
      <circle cx="21.500" cy="32.500" r="4.200" fill="#5CC8CF" />
      <circle cx="21.900" cy="32.500" r="2" fill="#0A1419" />
      <circle cx="42.500" cy="32.500" r="4.200" fill="#F5C518" />
      <circle cx="42.100" cy="32.500" r="2" fill="#0A1419" />
      <path
        d="M27.500 43.200c0-1.500 2-2.200 4.500-2.200s4.500.7 4.500 2.200c0 2.300-2.700 4.300-4.500 4.300s-4.500-2-4.500-4.300z"
        fill="#14222A"
      />
      <path
        d="M32 47v2.800M32 49.800c-1.500 2-3.800 2-5 .8M32 49.800c1.500 2 3.800 2 5 .8"
        fill="none"
        stroke="#14222A"
        strokeWidth="1.500"
        strokeLinecap="round"
      />
    </svg>
  );
}
