import React, { useEffect, useRef, useState } from 'react';
import * as Popover from '@radix-ui/react-popover';
import { IconHelp } from '../lib/icons';
import styles from './HelpPopover.module.css';

interface HelpPopoverProps {
  ariaLabel: string;
  children: React.ReactNode;
  side?: 'top' | 'bottom' | 'left' | 'right';
  align?: 'start' | 'center' | 'end';
}

export const HelpPopover: React.FC<HelpPopoverProps> = ({
  ariaLabel,
  children,
  side = 'bottom',
  align = 'end',
}) => {
  const [open, setOpen] = useState(false);
  const closeTimer = useRef<number | null>(null);
  const openedByHoverRef = useRef(false);

  const clearTimer = () => {
    if (closeTimer.current !== null) {
      window.clearTimeout(closeTimer.current);
      closeTimer.current = null;
    }
  };

  useEffect(() => clearTimer, []);

  const scheduleOpen = (fromHover = false) => {
    clearTimer();
    if (fromHover && !open) {
      openedByHoverRef.current = true;
    }
    setOpen(true);
  };

  const scheduleClose = () => {
    clearTimer();
    closeTimer.current = window.setTimeout(() => {
      closeTimer.current = null;
      openedByHoverRef.current = false;
      setOpen(false);
    }, 120);
  };

  return (
    <Popover.Root
      open={open}
      onOpenChange={(next) => {
        clearTimer();
        if (!next && openedByHoverRef.current) {
          // Clicking right after hover pins it open instead of flashing shut immediately.
          openedByHoverRef.current = false;
          setOpen(true);
          return;
        }
        openedByHoverRef.current = false;
        setOpen(next);
      }}
    >
      <Popover.Trigger asChild>
        <button
          type="button"
          className={styles.trigger}
          aria-label={ariaLabel}
          onPointerEnter={() => scheduleOpen(true)}
          onPointerLeave={scheduleClose}
          onFocus={() => scheduleOpen(false)}
          onBlur={scheduleClose}
        >
          <IconHelp size={15} />
        </button>
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          side={side}
          align={align}
          sideOffset={8}
          className={styles.content}
          role="tooltip"
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
          onFocusOutside={(e) => e.preventDefault()}
          onPointerEnter={() => scheduleOpen(true)}
          onPointerLeave={scheduleClose}
        >
          {children}
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  );
};
