import { useEffect, useRef, useState } from 'react';
import { Loader2 } from 'lucide-react';

type MermaidApi = (typeof import('mermaid'))['default'];

// mermaid is large: it is loaded with a dynamic import the first time a diagram renders, so it
// stays out of the main bundle chunk. One shared promise; initialize runs once.
let loader: Promise<MermaidApi> | null = null;
function loadMermaid(): Promise<MermaidApi> {
  if (!loader) {
    loader = import('mermaid')
      .then((m) => {
        const mermaid = m.default;
        mermaid.initialize({
          startOnLoad: false,
          securityLevel: 'strict',
          theme: 'neutral',
          fontFamily: 'ui-sans-serif, system-ui, sans-serif',
          flowchart: { useMaxWidth: true, htmlLabels: false },
        });
        return mermaid;
      })
      .catch((e) => {
        loader = null; // a failed chunk load may succeed on the next try
        throw e;
      });
  }
  return loader;
}

let seq = 0;

/**
 * Renders Mermaid source as SVG (securityLevel strict: no scripts, no HTML labels, no clicks).
 * Invalid source shows the parser's message and the raw source instead. The SVG scales down to
 * the container's width; very wide diagrams scroll sideways.
 */
export default function MermaidDiagram({ source, label = 'Diagram', className = '' }: { source: string; label?: string; className?: string }) {
  const [svg, setSvg] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const idRef = useRef(`kb-mermaid-${++seq}`);
  const text = source.trim();

  useEffect(() => {
    if (!text) {
      setSvg(null);
      setError(null);
      return;
    }
    let live = true;
    const id = `${idRef.current}-${++seq}`;
    setBusy(true);
    loadMermaid()
      .then((m) => m.render(id, text))
      .then((r) => {
        if (!live) return;
        setSvg(r.svg);
        setError(null);
      })
      .catch((e: unknown) => {
        // mermaid leaves its scratch elements behind when parsing fails.
        document.getElementById(`d${id}`)?.remove();
        document.getElementById(id)?.remove();
        if (!live) return;
        setSvg(null);
        setError(e instanceof Error ? e.message : String(e ?? 'Could not render the diagram'));
      })
      .finally(() => {
        if (live) setBusy(false);
      });
    return () => {
      live = false;
    };
  }, [text]);

  if (!text) return null;
  if (error) {
    return (
      <div className={`space-y-2 min-w-0 ${className}`} role="group" aria-label={`${label} (could not render)`}>
        <p role="alert" className="text-sm text-red-700 bg-red-50 border border-red-100 rounded-lg px-3 py-2 break-words whitespace-pre-wrap">
          {error}
        </p>
        <pre className="text-xs font-mono bg-gray-50 border border-gray-200 rounded-lg p-3 overflow-x-auto whitespace-pre">{text}</pre>
      </div>
    );
  }
  return (
    <div className={`relative min-w-0 ${className}`}>
      {svg ? (
        <div
          role="img"
          aria-label={label}
          className={`overflow-x-auto [&_svg]:max-w-full [&_svg]:h-auto [&_svg]:mx-auto transition-opacity duration-150 ${busy ? 'opacity-60' : 'opacity-100'}`}
          // Produced by mermaid with securityLevel 'strict' (sanitised, no script or HTML labels).
          dangerouslySetInnerHTML={{ __html: svg }}
        />
      ) : (
        <p className="text-sm text-gray-500 inline-flex items-center gap-2 py-4">
          <Loader2 className="w-4 h-4 motion-safe:animate-spin" aria-hidden="true" /> Drawing the diagram…
        </p>
      )}
    </div>
  );
}
