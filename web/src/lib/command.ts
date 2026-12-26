import type { Command } from "../api/claude";

/** 入力の途中を含めて、スラッシュコマンドの名前だけが書かれていれば返す。 */
export const typedCommand = (text: string) => /^\s*\/([^\s/]*)$/.exec(text)?.[1];

/** 発言の先頭にある、スラッシュコマンドの名前。 */
export const commandName = (text: string) => /^\s*\/([^\s/]+)(?:\s|$)/.exec(text)?.[1];

const namesOf = ({ name, aliases = [] }: Command) => [name, ...aliases];

export const findCommand = (commands: Command[], name: string) =>
  commands.find((command) => namesOf(command).includes(name));

/** 名前の先頭が一致するものを、途中が一致するものより先に並べる。 */
export function matchCommands(commands: Command[], query: string) {
  const lower = query.toLowerCase();
  const rank = (command: Command) => {
    const names = namesOf(command).map((name) => name.toLowerCase());
    if (names.some((name) => name.startsWith(lower))) return 0;
    return names.some((name) => name.includes(lower)) ? 1 : 2;
  };
  return commands
    .map((command) => ({ command, rank: rank(command) }))
    .filter((match) => match.rank < 2)
    .toSorted((a, b) => a.rank - b.rank)
    .map((match) => match.command);
}
