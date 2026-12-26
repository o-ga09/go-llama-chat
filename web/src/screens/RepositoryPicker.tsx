import { ChevronDown, FolderGit2 } from "lucide-react";
import { Popover } from "radix-ui";
import { useState } from "react";
import type { CodeRepository } from "../api/sessions";
import {
  RepositoryEmpty,
  RepositoryFixed,
  RepositoryLabel,
  RepositoryList,
  RepositoryName,
  RepositoryOption,
  RepositoryPanel,
  RepositoryPath,
  RepositorySearch,
  RepositoryTrigger,
} from "../components/ui/repository";
import { useChatActions } from "../hooks/useChatActions";
import { useRepositories } from "../hooks/useClaude";

const GITHUB_NAME = /^[A-Za-z0-9][A-Za-z0-9-]*\/[\w-][\w.-]*$/;

/** 「https://github.com/owner/name」でも「owner/name」でも受け付ける。 */
const githubName = (text: string) => {
  const name = text
    .trim()
    .replace(/^https:\/\/github\.com\//, "")
    .replace(/(\.git)?\/?$/, "");
  return GITHUB_NAME.test(name) ? name : undefined;
};

export const repositoryName = ({ path, github }: CodeRepository) =>
  github ?? path?.split("/").at(-1) ?? "";

/** Claudeに扱わせるリポジトリを選ぶ。 */
export function RepositoryPicker() {
  const { repository, repositoryFixed, setRepository } = useChatActions();
  const [open, setOpen] = useState(false);
  if (repositoryFixed) {
    return (
      repository && (
        <RepositoryFixed>
          <FolderGit2 size={16} />
          <RepositoryLabel>{repositoryName(repository)}</RepositoryLabel>
        </RepositoryFixed>
      )
    );
  }
  const choose = (chosen: CodeRepository | undefined) => {
    setRepository(chosen);
    setOpen(false);
  };
  return (
    <Popover.Root open={open} onOpenChange={setOpen}>
      <RepositoryTrigger aria-label="リポジトリを選ぶ">
        <FolderGit2 size={16} />
        <RepositoryLabel>{repository ? repositoryName(repository) : "リポジトリ"}</RepositoryLabel>
        <ChevronDown size={14} />
      </RepositoryTrigger>
      <Popover.Portal>
        <RepositoryPanel align="start" sideOffset={8} collisionPadding={16} aria-label="リポジトリ">
          <Choices selected={repository} onChoose={choose} />
        </RepositoryPanel>
      </Popover.Portal>
    </Popover.Root>
  );
}

type ChoicesProps = {
  selected: CodeRepository | undefined;
  onChoose: (repository: CodeRepository | undefined) => void;
};

function Choices({ selected, onChoose }: ChoicesProps) {
  const [query, setQuery] = useState("");
  const { data: repositories = [], isLoading } = useRepositories();
  const github = githubName(query);
  const matched = repositories.filter(({ path }) =>
    path.toLowerCase().includes(query.trim().toLowerCase()),
  );
  return (
    <>
      <RepositorySearch
        aria-label="リポジトリを探す"
        placeholder="名前で探すか、owner/name を入力"
        value={query}
        onChange={(event) => setQuery(event.target.value)}
      />
      <RepositoryList>
        {selected && (
          <li>
            <RepositoryOption onClick={() => onChoose(undefined)}>
              <RepositoryName>使わない</RepositoryName>
            </RepositoryOption>
          </li>
        )}
        {github && (
          <li>
            <RepositoryOption onClick={() => onChoose({ github })}>
              <RepositoryName>{github}</RepositoryName>
              <RepositoryPath>GitHubから取得</RepositoryPath>
            </RepositoryOption>
          </li>
        )}
        {matched.map(({ path, name }) => (
          <li key={path}>
            <RepositoryOption
              aria-pressed={selected?.path === path}
              onClick={() => onChoose({ path })}
            >
              <RepositoryName>{name}</RepositoryName>
              <RepositoryPath>{path}</RepositoryPath>
            </RepositoryOption>
          </li>
        ))}
      </RepositoryList>
      {!isLoading && !github && matched.length === 0 && (
        <RepositoryEmpty>
          見つかりません。GitHubのリポジトリは owner/name で指定できます。
        </RepositoryEmpty>
      )}
    </>
  );
}
