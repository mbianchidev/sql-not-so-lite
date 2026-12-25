import { formatBytes } from '../utils/format';

const LIMITS = [64 * 1024, 1024 ** 2, 16 * 1024 ** 2, 256 * 1024 ** 2, 4 * 1024 ** 3];
const HEIGHTS = [8, 11, 13, 16, 18, 20];

/** A file size drawn as plates on a bar: every step up is roughly 16 times heavier. */
export function SizePlates({ bytes }: { bytes: number }) {
  const step = LIMITS.findIndex((limit) => bytes < limit);
  const heaviest = step < 0 ? LIMITS.length : step;
  return (
    <span className="size-plates">
      <svg viewBox="0 0 38 20" aria-hidden="true">
        <rect y="9" width="38" height="2" rx="1" className="plate-bar" />
        {HEIGHTS.slice(0, heaviest + 1).reverse().map((height, index) => (
          <rect key={height} x={3 + index * 5.5} y={(20 - height) / 2} width="4.5" height={height} rx="1" className={`plate-${heaviest - index}`} />
        ))}
      </svg>
      {formatBytes(bytes)}
    </span>
  );
}
