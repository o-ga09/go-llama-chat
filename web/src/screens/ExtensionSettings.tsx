import { useState } from "react";
import {
  deleteExtension,
  type Extension,
  type ExtensionId,
  type ExtensionList as List,
} from "../api/extensions";
import { Actions, PrimaryButton, SecondaryButton } from "../components/ui/delegation";
import {
  CopiedItem,
  CopiedName,
  DangerButton,
  DeletePanel,
  EmptyNote,
  ExtensionItem,
  ExtensionKindName,
  ExtensionList,
  ExtensionName,
  ExtensionNote,
  Extensions,
  ExtensionTitle,
  Notice,
} from "../components/ui/extension";
import { Alert } from "../components/ui/layout";
import { SettingRow, SettingsNote, SettingText, SettingTitle } from "../components/ui/settings";
import { useExtensions, useUpdateExtensions } from "../hooks/useExtensions";
import { extensionKinds, sameName } from "../lib/extension";

const isSame = (a: ExtensionId, b: ExtensionId) => a.kind === b.kind && a.name === b.name;

type Props = {
  /** 直前に登録か変更をしたことの知らせ。 */
  notice: string;
  onNotice: (notice: string) => void;
  onAdd: () => void;
  onEdit: (extension: Extension) => void;
};

/** 登録したスキルなどと、普段の設定から写したものの一覧。 */
export function ExtensionSettings({ notice, onNotice, onAdd, onEdit }: Props) {
  const { data: list, error } = useExtensions();
  return (
    <Extensions>
      <Notice role="status">{notice}</Notice>
      {error && <Alert role="alert">{error.message}</Alert>}
      {list && (
        <>
          <section>
            <SettingRow>
              <SettingText>
                <SettingTitle>画面から登録したもの</SettingTitle>
                <SettingsNote>変えた内容は、次に作業環境を起動したときから使います</SettingsNote>
              </SettingText>
              <PrimaryButton onClick={onAdd}>登録する</PrimaryButton>
            </SettingRow>
            <Registered list={list} onNotice={onNotice} onEdit={onEdit} />
          </section>
          <Copied list={list} />
        </>
      )}
    </Extensions>
  );
}

type RegisteredProps = { list: List } & Pick<Props, "onNotice" | "onEdit">;

function Registered({ list: { registered, copied }, onNotice, onEdit }: RegisteredProps) {
  const [deleting, setDeleting] = useState<ExtensionId>();
  if (registered.length === 0) {
    return (
      <EmptyNote>
        まだありません。よく頼む作業の手順を登録すると、Claudeが同じやり方で進めます。
      </EmptyNote>
    );
  }
  return (
    <ExtensionList aria-label="画面から登録したもの">
      {registered.map((extension) => {
        const { kind, name, description } = extension;
        const overrides = copied.some((c) => sameName(c, extension));
        return (
          <ExtensionItem key={`${kind}/${name}`}>
            {deleting && isSame(deleting, extension) ? (
              <DeleteConfirm
                id={extension}
                overrides={overrides}
                onCancel={() => setDeleting(undefined)}
                onDeleted={() => {
                  setDeleting(undefined);
                  onNotice(`「${name}」を削除しました。`);
                }}
              />
            ) : (
              <SettingRow>
                <SettingText>
                  <ExtensionTitle>
                    <ExtensionName>{name}</ExtensionName>
                    <ExtensionKindName>{extensionKinds[kind].name}</ExtensionKindName>
                  </ExtensionTitle>
                  <SettingsNote>{description}</SettingsNote>
                  {overrides && (
                    <ExtensionNote>普段の設定の同じ名前のものより優先します</ExtensionNote>
                  )}
                </SettingText>
                <Actions>
                  <SecondaryButton aria-label={`${name}を変更`} onClick={() => onEdit(extension)}>
                    変更
                  </SecondaryButton>
                  <SecondaryButton
                    aria-label={`${name}を削除`}
                    onClick={() => {
                      onNotice("");
                      setDeleting(extension);
                    }}
                  >
                    削除
                  </SecondaryButton>
                </Actions>
              </SettingRow>
            )}
          </ExtensionItem>
        );
      })}
    </ExtensionList>
  );
}

type DeleteConfirmProps = {
  id: ExtensionId;
  overrides: boolean;
  onCancel: () => void;
  onDeleted: () => void;
};

function DeleteConfirm({ id, overrides, onCancel, onDeleted }: DeleteConfirmProps) {
  const { mutate: update, isPending, error } = useUpdateExtensions();
  return (
    <DeletePanel role="group" aria-label="削除の確認">
      <div>
        <ExtensionName>「{id.name}」を削除しますか？</ExtensionName>
        <ExtensionNote>
          元に戻せません。
          {overrides && "削除した後は、普段の設定にある同じ名前のものを使います。"}
        </ExtensionNote>
      </div>
      {error && <Alert role="alert">{error.message}</Alert>}
      <Actions>
        <DangerButton
          disabled={isPending}
          onClick={() => update(() => deleteExtension(id), { onSuccess: onDeleted })}
        >
          削除する
        </DangerButton>
        <SecondaryButton autoFocus disabled={isPending} onClick={onCancel}>
          やめる
        </SecondaryButton>
      </Actions>
    </DeletePanel>
  );
}

function Copied({ list: { copied } }: { list: List }) {
  return (
    <section>
      <SettingTitle>普段の設定から写したもの</SettingTitle>
      <SettingsNote>
        <code>~/.claude</code> にあるものです。変えるときは、元のファイルを変えてください。
      </SettingsNote>
      {copied.length === 0 ? (
        <EmptyNote>ありません。</EmptyNote>
      ) : (
        <ExtensionList aria-label="普段の設定から写したもの">
          {copied.map(({ kind, name, overridden }, index) => (
            // 別のフォルダーに、同じ名前のエージェントがあることもある。
            <CopiedItem key={`${kind}/${name}/${index}`} data-overridden={!!overridden}>
              <CopiedName>{name}</CopiedName>
              <ExtensionKindName>
                {extensionKinds[kind].name}
                {overridden && "、画面から登録したものを使うため、使いません"}
              </ExtensionKindName>
            </CopiedItem>
          ))}
        </ExtensionList>
      )}
    </section>
  );
}
