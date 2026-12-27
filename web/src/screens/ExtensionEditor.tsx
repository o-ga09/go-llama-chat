import { ArrowLeft, X } from "lucide-react";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import {
  createExtension,
  type Extension,
  type ExtensionKind,
  updateExtension,
} from "../api/extensions";
import { Actions, PrimaryButton, SecondaryButton } from "../components/ui/delegation";
import {
  AttachedFile,
  AttachedFiles,
  AttachedPath,
  AttachedSize,
  CodeArea,
  ExtensionForm,
  ExtensionNote,
  Field,
  FieldError,
  FieldLabel,
  FilePicker,
  FormHeader,
  FormTitle,
  KindFieldset,
  KindLegend,
  KindOption,
  KindOptions,
  TextArea,
  TextInput,
} from "../components/ui/extension";
import { Alert, IconButton } from "../components/ui/layout";
import { SettingRow, SettingsNote, SettingText, SettingTitle } from "../components/ui/settings";
import { useExtensions, useReadExtension, useUpdateExtensions } from "../hooks/useExtensions";
import {
  blankExtension,
  checkExtension,
  type ExtensionErrors,
  extensionKinds,
  sameName,
} from "../lib/extension";
import { formatFileSize } from "../lib/fileSize";

type Props = {
  /** 変更するもの。省略すると、新しく登録する。 */
  original?: Extension;
  onBack: () => void;
  onSaved: (notice: string) => void;
};

/** スキルなどを、画面で書くか、ファイルから読み込んで登録する。 */
export function ExtensionEditor({ original, onBack, onSaved }: Props) {
  const id = useId();
  const title = useRef<HTMLHeadingElement>(null);
  const [draft, setDraft] = useState(original ?? blankExtension);
  const [errors, setErrors] = useState<ExtensionErrors>({});
  const { data: list } = useExtensions();
  const { mutate: save, isPending: saving, error: saveError } = useUpdateExtensions();
  const file = useReadExtension();
  const text = extensionKinds[draft.kind];
  const skipped = file.data?.skipped ?? [];
  const others = list?.registered.filter(
    (e) => !original || e.kind !== original.kind || e.name !== original.name,
  );

  useEffect(() => title.current?.focus(), []);

  const change = (changes: Partial<Extension>) => {
    setDraft((current) => ({ ...current, ...changes }));
    setErrors({});
  };

  const chooseKind = (kind: ExtensionKind) => {
    file.reset();
    change({ kind, files: kind === "skill" ? draft.files : [] }); // ファイルを持てるのはスキルだけ
  };

  const load = (chosen: File) =>
    file.mutate(
      { kind: draft.kind, file: chosen },
      {
        onSuccess: ({ name, description, content, options, files }) =>
          change({
            // 変更しているときは、別のものにならないように名前を残す。
            name: original ? draft.name : name || draft.name,
            description,
            content,
            options,
            files,
          }),
      },
    );

  const submit = (event: FormEvent) => {
    event.preventDefault();
    const found = checkExtension(draft, others ?? []);
    setErrors(found);
    if (Object.keys(found).length > 0) return;
    save(() => (original ? updateExtension(original, draft) : createExtension(draft)), {
      onSuccess: () => onSaved(`「${draft.name}」を${original ? "変更" : "登録"}しました。`),
    });
  };

  return (
    <>
      <FormHeader>
        <IconButton aria-label="一覧に戻る" onClick={onBack}>
          <ArrowLeft size={18} />
        </IconButton>
        <FormTitle ref={title} tabIndex={-1}>
          {original ? `${text.name}を変更` : "スキルなどを登録"}
        </FormTitle>
      </FormHeader>
      <ExtensionForm noValidate onSubmit={submit}>
        <div>
          <SettingRow>
            <SettingText>
              <SettingsNote>{text.fileNote}</SettingsNote>
            </SettingText>
            <FilePicker>
              ファイルから読み込む
              <input
                type="file"
                accept={text.accept}
                disabled={file.isPending || saving}
                onChange={(event) => {
                  const chosen = event.target.files?.[0];
                  event.target.value = ""; // 直した同じファイルを、もう一度選べるようにする
                  if (chosen) load(chosen);
                }}
              />
            </FilePicker>
          </SettingRow>
          {file.error && <Alert role="alert">{file.error.message}</Alert>}
          {skipped.length > 0 && (
            <ExtensionNote role="status">
              秘密を含むことがあるため、{skipped.join("、")} は外しました。
            </ExtensionNote>
          )}
        </div>
        {!original && (
          <KindFieldset>
            <KindLegend>種類</KindLegend>
            <KindOptions>
              {Object.entries(extensionKinds).map(([kind, { name }]) => (
                <KindOption key={kind}>
                  <input
                    type="radio"
                    name={`${id}kind`}
                    checked={draft.kind === kind}
                    onChange={() => chooseKind(kind as ExtensionKind)}
                  />
                  {name}
                </KindOption>
              ))}
            </KindOptions>
            <SettingsNote>{text.note}</SettingsNote>
          </KindFieldset>
        )}
        <Field>
          <FieldLabel htmlFor={`${id}name`}>名前</FieldLabel>
          <TextInput
            id={`${id}name`}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            maxLength={64}
            placeholder="meeting-minutes"
            aria-describedby={`${id}name-note`}
            aria-invalid={!!errors.name}
            value={draft.name}
            onChange={(event) => change({ name: event.target.value })}
          />
          <div id={`${id}name-note`}>
            {errors.name && <FieldError role="alert">{errors.name}</FieldError>}
            <SettingsNote>
              半角の英小文字、数字、ハイフン
              {draft.kind !== "agent" && `。/${draft.name || "meeting-minutes"} で呼び出せます。`}
            </SettingsNote>
            {list?.copied.some((c) => sameName(c, draft)) && (
              <ExtensionNote>
                普段の設定にも同じ名前のものがあります。こちらを優先して使います。
              </ExtensionNote>
            )}
          </div>
        </Field>
        <Field>
          <FieldLabel htmlFor={`${id}description`}>説明</FieldLabel>
          <TextArea
            id={`${id}description`}
            rows={2}
            maxLength={1024}
            placeholder="会議の文字起こしを、決定事項と宿題に分けて議事録にまとめる"
            aria-describedby={`${id}description-note`}
            aria-invalid={!!errors.description}
            value={draft.description}
            onChange={(event) => change({ description: event.target.value })}
          />
          <div id={`${id}description-note`}>
            {errors.description && <FieldError role="alert">{errors.description}</FieldError>}
            <SettingsNote>
              {draft.kind === "command"
                ? "コマンドの候補に表示します"
                : "Claudeが、いつ使うかを決める手がかりになります"}
            </SettingsNote>
          </div>
        </Field>
        <Field>
          <FieldLabel htmlFor={`${id}content`}>Claudeへの指示</FieldLabel>
          <CodeArea
            id={`${id}content`}
            rows={9}
            spellCheck={false}
            placeholder="手順や守ってほしいことを、Markdownで書きます"
            aria-describedby={errors.content && `${id}content-error`}
            aria-invalid={!!errors.content}
            value={draft.content}
            onChange={(event) => change({ content: event.target.value })}
          />
          {errors.content && (
            <FieldError id={`${id}content-error`} role="alert">
              {errors.content}
            </FieldError>
          )}
        </Field>
        {(original?.options || file.data?.options || draft.options) && (
          <Field>
            <FieldLabel htmlFor={`${id}options`}>そのほかの設定</FieldLabel>
            <CodeArea
              id={`${id}options`}
              rows={3}
              spellCheck={false}
              aria-describedby={`${id}options-note`}
              value={draft.options}
              onChange={(event) => change({ options: event.target.value })}
            />
            <SettingsNote id={`${id}options-note`}>
              ファイルの先頭に書かれていた、使えるツールやモデルなどの設定です
            </SettingsNote>
          </Field>
        )}
        {draft.files.length > 0 && (
          <div>
            <SettingTitle>一緒に使うファイル</SettingTitle>
            <AttachedFiles aria-label="一緒に使うファイル">
              {draft.files.map(({ path, size }) => (
                <AttachedFile key={path}>
                  <AttachedPath>{path}</AttachedPath>
                  <AttachedSize>{formatFileSize(size)}</AttachedSize>
                  <IconButton
                    type="button"
                    aria-label={`${path}を外す`}
                    onClick={() => change({ files: draft.files.filter((f) => f.path !== path) })}
                  >
                    <X size={16} />
                  </IconButton>
                </AttachedFile>
              ))}
            </AttachedFiles>
          </div>
        )}
        {saveError && <Alert role="alert">{saveError.message}</Alert>}
        <Actions>
          <PrimaryButton type="submit" disabled={saving || file.isPending}>
            {original ? "変更を保存" : "登録する"}
          </PrimaryButton>
          <SecondaryButton type="button" disabled={saving} onClick={onBack}>
            キャンセル
          </SecondaryButton>
        </Actions>
      </ExtensionForm>
    </>
  );
}
