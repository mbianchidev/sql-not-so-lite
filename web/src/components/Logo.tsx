export function Logo() {
  return (
    <div className="logo">
      <svg viewBox="0 0 48 32" aria-hidden="true">
        <rect y="13" width="48" height="6" rx="3" fill="var(--logo-bar)" />
        <g fill="var(--accent)">
          <path d="M4 5v22c0 4 14 4 14 0V5Z" />
          <path d="M30 5v22c0 4 14 4 14 0V5Z" />
        </g>
        <path d="M4 12c0 4 14 4 14 0M4 20c0 4 14 4 14 0M30 12c0 4 14 4 14 0M30 20c0 4 14 4 14 0" fill="none" stroke="var(--bg-primary)" strokeWidth="2" />
        <g fill="var(--accent-hover)">
          <ellipse cx="11" cy="5" rx="7" ry="3" />
          <ellipse cx="37" cy="5" rx="7" ry="3" />
        </g>
      </svg>
      <h1>sql-not-so-lite</h1>
    </div>
  );
}
