/** 表示は最大56px。高解像度の画面でも粗く見えない大きさにする。 */
const ICON_SIZE = 128;

/** 画像の中央を正方形に切り抜き、アイコン用に縮小する。 */
export async function toIconDataUrl(file: File): Promise<string> {
  const image = await createImageBitmap(file).catch((cause: unknown) => {
    throw new Error("画像を読み込めませんでした", { cause });
  });
  const side = Math.min(image.width, image.height);
  const canvas = document.createElement("canvas");
  canvas.width = ICON_SIZE;
  canvas.height = ICON_SIZE;
  const context = canvas.getContext("2d")!;
  context.imageSmoothingQuality = "high";
  context.drawImage(
    image,
    (image.width - side) / 2,
    (image.height - side) / 2,
    side,
    side,
    0,
    0,
    ICON_SIZE,
    ICON_SIZE,
  );
  image.close();
  // WebPに対応しないブラウザではPNGになる。サーバーはどちらも受け付ける。
  return canvas.toDataURL("image/webp", 0.9);
}
