import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import styles from './AnchoredDisclosure.module.css';

interface AnchoredDisclosureProps {
  budgetLines: number;
  fallbackPreviewLines: number;
  expandAriaLabel: string;
  collapseAriaLabel: string;
  expandHintLabel?: string;
  className?: string;
  children: React.ReactNode;
}

/**
 * Implements DESIGN.md's exact half-line preview & anchored downward floating disclosure:
 * - Short content displays inline, fully selectable, with no floating card.
 * - Overflowing content cuts at the midpoint of the last visible real text line (+3px)
 *   with an end fade mask, non-selectable in collapsed state.
 * - Hover lifts internal surface 2px with soft back-glow (NEVER auto-opens on hover).
 * - Click / Enter / Space expands downward as an anchored floating overlay without changing
 *   parent flow height or shifting subsequent cards; captures wheel events inside; resets
 *   internal scrollTop = 0 when collapsed.
 */
export const AnchoredDisclosure: React.FC<AnchoredDisclosureProps> = ({
  budgetLines,
  fallbackPreviewLines,
  expandAriaLabel,
  collapseAriaLabel,
  expandHintLabel,
  className,
  children,
}) => {
  const wrapperRef = useRef<HTMLDivElement>(null);
  const contentRef = useRef<HTMLDivElement>(null);
  const [overflows, setOverflows] = useState(false);
  const [previewHeight, setPreviewHeight] = useState<number | null>(null);
  const [expanded, setExpanded] = useState(false);
  const [lockedHeight, setLockedHeight] = useState<number | null>(null);

  const measure = useCallback(() => {
    const el = contentRef.current;
    if (!el || expanded) return;
    const cs = window.getComputedStyle(el);
    const lineHeight = parseFloat(cs.lineHeight) || parseFloat(cs.fontSize) * 1.55 || 22;
    const budgetPx = lineHeight * budgetLines;

    if (el.scrollHeight <= budgetPx + 1) {
      setOverflows(false);
      setPreviewHeight(null);
      return;
    }

    // Measure actual line boxes via Range.getClientRects() so cut falls on real text midpoint.
    let cutPx = lineHeight * fallbackPreviewLines;
    try {
      const boxTop = el.getBoundingClientRect().top;
      const range = document.createRange();
      range.selectNodeContents(el);
      const rects = Array.from(range.getClientRects()).filter((r) => r.height > 1 && r.width > 1);
      // Group overlapping inline rects into logical visual lines.
      const lines: { top: number; bottom: number }[] = [];
      for (const r of rects) {
        const relTop = r.top - boxTop;
        const relBottom = r.bottom - boxTop;
        if (relTop > budgetPx) continue;
        const last = lines[lines.length - 1];
        if (last && Math.abs(relTop - last.top) < lineHeight * 0.45) {
          last.bottom = Math.max(last.bottom, relBottom);
        } else {
          lines.push({ top: relTop, bottom: relBottom });
        }
      }
      if (lines.length > 0) {
        const targetLine = lines[Math.min(lines.length - 1, budgetLines - 1)];
        const mid = targetLine.top + (targetLine.bottom - targetLine.top) / 2 + 3;
        const minCut = lineHeight * 0.5;
        const maxCut = lineHeight * (budgetLines - 0.35);
        cutPx = Math.max(minCut, Math.min(maxCut, mid));
      }
    } catch {
      cutPx = lineHeight * fallbackPreviewLines;
    }

    setOverflows(true);
    setPreviewHeight(Math.round(cutPx));
  }, [budgetLines, fallbackPreviewLines, expanded]);

  useLayoutEffect(() => {
    measure();
    const el = wrapperRef.current;
    if (!el || typeof ResizeObserver === 'undefined') return;
    const ro = new ResizeObserver(() => measure());
    ro.observe(el);
    return () => ro.disconnect();
  }, [measure, children]);

  const collapse = useCallback(() => {
    setExpanded(false);
    setLockedHeight(null);
    if (contentRef.current) {
      contentRef.current.scrollTop = 0;
    }
  }, []);

  const expand = useCallback(() => {
    if (!overflows) return;
    const h = wrapperRef.current?.offsetHeight ?? previewHeight;
    if (h) setLockedHeight(h);
    setExpanded(true);
  }, [overflows, previewHeight]);

  useEffect(() => {
    if (!expanded) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.stopPropagation();
        collapse();
      }
    };
    const onResize = () => collapse();
    window.addEventListener('keydown', onKey);
    window.addEventListener('resize', onResize);
    return () => {
      window.removeEventListener('keydown', onKey);
      window.removeEventListener('resize', onResize);
    };
  }, [expanded, collapse]);

  // Native non-passive wheel containment inside expanded floating overlay so scrolling never leaks to page.
  useEffect(() => {
    if (!expanded) return;
    const el = contentRef.current;
    if (!el) return;
    const onWheel = (e: WheelEvent) => {
      if (e.ctrlKey) return;
      const canScroll = el.scrollHeight > el.clientHeight + 1;
      if (!canScroll) {
        e.preventDefault();
        e.stopPropagation();
        return;
      }
      const atTop = el.scrollTop <= 0 && e.deltaY < 0;
      const atBottom = el.scrollTop + el.clientHeight >= el.scrollHeight - 1 && e.deltaY > 0;
      if (atTop || atBottom) {
        e.preventDefault();
      }
      e.stopPropagation();
    };
    el.addEventListener('wheel', onWheel, { passive: false });
    return () => el.removeEventListener('wheel', onWheel);
  }, [expanded]);

  const handleToggleClick = (e: React.MouseEvent) => {
    if (!overflows) return;
    if ((e.target as HTMLElement).closest('a')) return;
    if (expanded) {
      const sel = window.getSelection();
      if (sel && !sel.isCollapsed) return; // Allow text selection inside expanded overlay!
      collapse();
    } else {
      expand();
    }
  };

  const handleKeyDown = (e: React.KeyboardEvent) => {
    if (!overflows) return;
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault();
      if (expanded) collapse();
      else expand();
    }
  };

  return (
    <div
      ref={wrapperRef}
      className={`${styles.wrapper} ${overflows ? styles.isCollapsible : ''} ${expanded ? styles.isExpanded : ''} ${className ?? ''}`}
      style={lockedHeight !== null ? { height: `${lockedHeight}px` } : undefined}
      role={overflows ? 'button' : undefined}
      tabIndex={overflows ? 0 : undefined}
      aria-expanded={overflows ? expanded : undefined}
      aria-label={overflows ? (expanded ? collapseAriaLabel : expandAriaLabel) : undefined}
      onClick={handleToggleClick}
      onKeyDown={handleKeyDown}
      onPointerLeave={(e) => {
        if (expanded && e.pointerType !== 'touch') {
          collapse();
        }
      }}
    >
      <div className={styles.surface}>
        <div
          ref={contentRef}
          className={`${styles.content} ${overflows && !expanded ? styles.clipped : ''} ${expanded ? styles.expandedScroll : ''}`}
          style={
            overflows && !expanded && previewHeight !== null
              ? { maxHeight: `${previewHeight}px` }
              : undefined
          }
        >
          {children}
        </div>
        {overflows && !expanded && expandHintLabel && (
          <span className={styles.expandHint} aria-hidden="true">
            {expandHintLabel}
          </span>
        )}
      </div>
    </div>
  );
};
