import { useEffect, useState } from 'react';

// 轻量类名拼接，零外部依赖（后台与公开站共用）。
export function cn(...inputs: unknown[]): string {
  return inputs.filter((input): input is string => typeof input === 'string' && input !== '').join(' ');
}

export function useMediaQuery(query: string): boolean {
  const [matches, setMatches] = useState(() => typeof window !== 'undefined' && window.matchMedia(query).matches);
  useEffect(() => {
    const media = window.matchMedia(query);
    setMatches(media.matches);
    const onChange = (event: MediaQueryListEvent) => setMatches(event.matches);
    media.addEventListener('change', onChange);
    return () => media.removeEventListener('change', onChange);
  }, [query]);
  return matches;
}
