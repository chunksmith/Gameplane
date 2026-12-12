import { ListBox, ListBoxItem, Select } from "@heroui/react";
import { useQueryClient } from "@tanstack/react-query";
import { Gauge, Sparkles } from "lucide-react";
import { defineMessages } from "react-intl";
import { Assistant, ASSISTANT_PICKS, modelLabel, type AssistantPick } from "@/lib/assistant";
import { useOptionalIntl } from "@/lib/i18n/format";
import { cn } from "@/lib/utils";

interface PickerProps {
  value: AssistantPick;
  onChange: (pick: AssistantPick) => void;
  isDisabled?: boolean;
  className?: string;
}

interface ModelPickerProps extends PickerProps {
  models?: string[];
}

const EFFORT_MESSAGES = defineMessages({
  low: { id: "web.components.assistant.model_picker.effort_low", defaultMessage: "Low", description: "Assistant effort picker: the low effort level, fastest and cheapest replies; keep it short" },
  medium: { id: "web.components.assistant.model_picker.effort_medium", defaultMessage: "Medium", description: "Assistant effort picker: the medium effort level; keep it short" },
  high: { id: "web.components.assistant.model_picker.effort_high", defaultMessage: "High", description: "Assistant effort picker: the high effort level; keep it short" },
  xhigh: { id: "web.components.assistant.model_picker.effort_xhigh", defaultMessage: "Extra high", description: "Assistant effort picker: the extra high effort level; keep it short" },
  max: { id: "web.components.assistant.model_picker.effort_max", defaultMessage: "Max", description: "Assistant effort picker: the maximum effort level, slowest and most thorough replies; keep it short" },
});

const isEffort = (key: unknown): key is keyof typeof EFFORT_MESSAGES => typeof key === "string" && key in EFFORT_MESSAGES;

export function ModelPicker({ value, onChange, models, isDisabled, className }: ModelPickerProps) {
  const intl = useOptionalIntl();
  const qc = useQueryClient();
  const label = intl.formatMessage({ id: "web.components.assistant.model_picker.label", defaultMessage: "Model", description: "Assistant model picker: accessible name of the dropdown above the message box that picks the assistant model; keep it short" });
  const picks = models ? ASSISTANT_PICKS.filter((pick) => models.includes(pick.model)) : ASSISTANT_PICKS;
  const current = ASSISTANT_PICKS.find((pick) => pick.model === value.model);
  const select = (key: unknown) => {
    const pick = picks.find((option) => option.model === key);
    if (!pick) return;
    onChange({ model: pick.model, effort: value.effort });
    void Assistant.saveModel(pick.model).then(() => qc.invalidateQueries({ queryKey: ["ai", "status"] })).catch(() => undefined);
  };
  return (
    <Select aria-label={label} selectedKey={current?.model ?? null} isDisabled={isDisabled} onSelectionChange={select}>
      <Select.Trigger data-chip className={cn(className, "bg-accent-soft text-accent-soft-foreground hover:bg-accent-soft/80")}>
        <Sparkles className="h-3 w-3" />
        <span>{current?.label ?? modelLabel(value.model)}</span>
        <Select.Indicator className="h-3 w-3" />
      </Select.Trigger>
      <Select.Popover className="rounded border border-border">
        <ListBox aria-label={label}>
          {picks.map((pick) => (
            <ListBoxItem key={pick.model} id={pick.model} textValue={pick.label}>
              <span className="flex flex-col">
                <span className="text-sm font-medium">{pick.label}</span>
                <span className="text-xs text-muted">{intl.formatMessage(pick.hint)}</span>
              </span>
            </ListBoxItem>
          ))}
        </ListBox>
      </Select.Popover>
    </Select>
  );
}

export function EffortPicker({ value, onChange, isDisabled, className }: PickerProps) {
  const intl = useOptionalIntl();
  const qc = useQueryClient();
  const label = intl.formatMessage({ id: "web.components.assistant.model_picker.effort_label", defaultMessage: "Effort", description: "Assistant effort picker: accessible name of the dropdown above the message box that picks how much effort Claude spends; the choice is saved for the user; keep it short" });
  const select = (key: unknown) => {
    if (!isEffort(key)) return;
    onChange({ model: value.model, effort: key });
    void Assistant.saveEffort(key).then(() => qc.invalidateQueries({ queryKey: ["ai", "status"] })).catch(() => undefined);
  };
  return (
    <Select aria-label={label} selectedKey={isEffort(value.effort) ? value.effort : null} isDisabled={isDisabled} onSelectionChange={select}>
      <Select.Trigger data-chip className={cn(className, "bg-foreground/5 text-muted hover:bg-foreground/10")}>
        <Gauge className="h-3 w-3" />
        <span>{isEffort(value.effort) ? intl.formatMessage(EFFORT_MESSAGES[value.effort]) : value.effort}</span>
        <Select.Indicator className="h-3 w-3" />
      </Select.Trigger>
      <Select.Popover className="rounded border border-border">
        <ListBox aria-label={label}>
          {Object.entries(EFFORT_MESSAGES).map(([effort, message]) => (
            <ListBoxItem key={effort} id={effort}>{intl.formatMessage(message)}</ListBoxItem>
          ))}
        </ListBox>
      </Select.Popover>
    </Select>
  );
}
