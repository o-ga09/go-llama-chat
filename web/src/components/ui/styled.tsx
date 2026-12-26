import type { ComponentProps, ElementType } from "react";

/**
 * Tailwindのクラスを固定したコンポーネントを作る。
 * 画面側から見た目を上書きできないよう、classNameは受け取らない。
 */
export function styled<T extends ElementType>(component: T, className: string) {
  const Component: ElementType = component;
  return function Styled(props: Omit<ComponentProps<T>, "className">) {
    return <Component {...props} className={className} />;
  };
}
