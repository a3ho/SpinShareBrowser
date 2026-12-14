import React from 'react';
import * as Select from '@radix-ui/react-select';
import { IconCheck, IconChevronDown } from '../lib/icons';
import styles from './ChoiceSelect.module.css';

export interface ChoiceOption {
  value: string;
  label: string;
  disabled?: boolean;
}

interface ChoiceSelectProps {
  id?: string;
  value: string;
  onValueChange: (val: string) => void;
  options: ChoiceOption[];
  ariaLabel: string;
  disabled?: boolean;
  className?: string;
}

export const ChoiceSelect: React.FC<ChoiceSelectProps> = ({
  id,
  value,
  onValueChange,
  options,
  ariaLabel,
  disabled,
  className,
}) => {
  return (
    <Select.Root value={value} onValueChange={onValueChange} disabled={disabled}>
      <Select.Trigger
        id={id}
        className={`${styles.trigger} ${className ?? ''}`}
        aria-label={ariaLabel}
      >
        <Select.Value />
        <Select.Icon className={styles.icon}>
          <IconChevronDown size={14} />
        </Select.Icon>
      </Select.Trigger>
      <Select.Portal>
        <Select.Content
          className={styles.content}
          position="popper"
          sideOffset={6}
          align="start"
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <Select.Viewport className={styles.viewport}>
            {options.map((opt) => (
              <Select.Item
                key={opt.value}
                value={opt.value}
                disabled={opt.disabled}
                className={styles.item}
              >
                <Select.ItemText>{opt.label}</Select.ItemText>
                <Select.ItemIndicator className={styles.indicator}>
                  <IconCheck size={14} />
                </Select.ItemIndicator>
              </Select.Item>
            ))}
          </Select.Viewport>
        </Select.Content>
      </Select.Portal>
    </Select.Root>
  );
};
