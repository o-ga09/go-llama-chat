import reactHooks from "eslint-plugin-react-hooks";
import tseslint from "typescript-eslint";

export default tseslint.config(
  { ignores: ["dist"] },
  tseslint.configs.recommended,
  reactHooks.configs.flat.recommended,
  {
    // Tailwindのクラスは components/ui に閉じ込め、画面コンポーネントには書かない。
    files: ["src/**/*.tsx"],
    ignores: ["src/components/ui/**"],
    rules: {
      "no-restricted-syntax": [
        "error",
        {
          selector: "JSXAttribute[name.name='className']",
          message: "画面コンポーネントにclassNameを書かず、components/ui のコンポーネントを使ってください。",
        },
      ],
    },
  },
);
