import js from "@eslint/js";
import path from "node:path";

const allowedPaths = new Set([path.resolve("internal/mask/dashboard.js"), path.resolve("eslint.config.mjs")]);
const localRules = {
  rules: {
    layout: {create(context) {return {Program(node) {if (!allowedPaths.has(context.filename)) context.report({node, message: "Unsupported JavaScript source location"});}};}},
    noComments: {create(context) {return {Program() {for (const comment of context.sourceCode.getAllComments()) context.report({loc: comment.loc, message: "Source comments are forbidden"});}};}}
  }
};

export default [
  {ignores: [".work/**", "node_modules/**", "artifacts/**", "dist/**", "modules/**"]},
  js.configs.recommended,
  {
    files: ["**/*.js", "**/*.mjs"],
    plugins: {local: localRules},
    languageOptions: {ecmaVersion: 2022, globals: {document: "readonly", window: "readonly", sessionStorage: "readonly", fetch: "readonly", DOMParser: "readonly", AbortController: "readonly", IntersectionObserver: "readonly", URL: "readonly", URLSearchParams: "readonly", FormData: "readonly", setTimeout: "readonly", clearTimeout: "readonly"}},
    rules: {
      "local/layout": "error", "local/noComments": "error", "camelcase": ["error", {properties: "never"}],
      "id-match": ["error", "^[a-z][a-zA-Z0-9]*$", {onlyDeclarations: true}],
      "no-eval": "error", "no-implied-eval": "error", "no-new-func": "error",
      "no-restricted-properties": ["error", {property: "innerHTML"}, {property: "outerHTML"}, {property: "insertAdjacentHTML"}]
    }
  }
];
