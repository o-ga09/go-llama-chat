import { useAui, useAuiState } from "@assistant-ui/react";
import { type ChangeEvent, type KeyboardEvent, useEffect, useId, useRef, useState } from "react";
import type { Command } from "../api/claude";
import {
  CommandHint,
  CommandName,
  CommandNote,
  CommandOption,
  CommandOptions,
  CommandPanel,
  CommandStatus,
  CommandTitle,
} from "../components/ui/command";
import { useChatActions } from "../hooks/useChatActions";
import { useCommands } from "../hooks/useClaude";
import { commandName, findCommand, matchCommands, typedCommand } from "../lib/command";

/** 「/」から始まる入力に、Claude Codeのスラッシュコマンドの候補を出す。 */
export function useCommandMenu() {
  const { target, setTarget, sessionId, repository } = useChatActions();
  const aui = useAui();
  const text = useAuiState((s) => s.composer.text);
  const listId = useId();
  const [selected, setSelected] = useState(0);
  const [dismissed, setDismissed] = useState(false);
  const toClaude = target === "claude";
  const query = typedCommand(text);
  const list = useCommands({
    typing: /^\s*\//.test(text),
    toClaude,
    sessionId,
    repository,
  });
  const known = list?.commands ?? [];
  const matched = query === undefined ? [] : matchCommands(known, query);
  const checking = toClaude && list?.ready === false;
  const open = query !== undefined && !dismissed && (matched.length > 0 || checking);
  const index = Math.min(selected, matched.length - 1);

  const choose = ({ name }: Command) => {
    aui.composer.setText(`/${name} `);
    if (!toClaude) setTarget("claude"); // 手元のモデルは、コマンドを実行できない
  };

  const onChange = (event: ChangeEvent<HTMLTextAreaElement>) => {
    setSelected(0);
    setDismissed(false);
    // 候補から選ばずに書いたときも、Claudeに送ることが送信の前に見えるようにする。
    const name = commandName(event.target.value);
    if (!toClaude && name && name !== commandName(text) && findCommand(known, name)) {
      setTarget("claude");
    }
  };

  const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (!open || event.nativeEvent.isComposing) return;
    if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    const current = matched[index];
    if (event.key === "Escape") setDismissed(true);
    else if (!current) return;
    else if (event.key === "ArrowDown") setSelected((index + 1) % matched.length);
    else if (event.key === "ArrowUp") setSelected((index || matched.length) - 1);
    else if (event.key === "Enter" || event.key === "Tab") choose(current);
    else return;
    event.preventDefault();
  };

  return {
    open,
    listId,
    commands: matched,
    index,
    checking,
    choose,
    inputProps: {
      onChange,
      onKeyDown,
      cancelOnEscape: !open, // 候補を閉じるつもりで、作業を止めてしまわないようにする
      "aria-autocomplete": "list" as const,
      "aria-controls": open ? listId : undefined,
      "aria-activedescendant": open && index >= 0 ? `${listId}-${index}` : undefined,
    },
  };
}

type Props = Omit<ReturnType<typeof useCommandMenu>, "inputProps">;

export function CommandMenu({ open, listId, commands, index, checking, choose }: Props) {
  const current = useRef<HTMLDivElement>(null);
  const name = commands[index]?.name;
  useEffect(() => {
    if (open && name) current.current?.scrollIntoView?.({ block: "nearest" });
  }, [open, name]);
  if (!open) return null;
  return (
    <CommandPanel>
      <CommandOptions id={listId} role="listbox" aria-label="スラッシュコマンド">
        {commands.map((command, i) => (
          <CommandOption
            key={command.name}
            ref={i === index ? current : undefined}
            id={`${listId}-${i}`}
            role="option"
            aria-selected={i === index}
            onMouseDown={(event) => event.preventDefault()} // 入力欄からフォーカスを移さない
            onClick={() => choose(command)}
          >
            <CommandTitle>
              <CommandName>/{command.name}</CommandName>
              {command.argumentHint && <CommandHint>{command.argumentHint}</CommandHint>}
            </CommandTitle>
            <CommandNote>{command.description}</CommandNote>
          </CommandOption>
        ))}
      </CommandOptions>
      {checking && (
        <CommandStatus role="status">
          作業環境を起動して、使えるコマンドを確かめています…
        </CommandStatus>
      )}
    </CommandPanel>
  );
}
