/**
 * Infima's element styles (a, table, ul, h1…) are unlayered, and unlayered CSS beats any cascade
 * layer whatever its specificity, so the design system's layered classes (.mm-btn, .mm-link) would
 * lose to `a { color }`. Lifting the design system's rules, and the site's own styles built on
 * them (marketing, document, docs), out of their layers lets ordinary specificity decide: a class
 * beats an element selector. Layers are matched by name and lifted after Tailwind has run, because
 * Tailwind inlines the @marmotdata imports itself, so the rules no longer carry their source file.
 * Tailwind's own `theme` layer stays: it only holds variables, and the tokens must outrank it.
 */
const LAYERS = /^(mm-[a-z]+|site)(\s*,\s*(mm-[a-z]+|site))*$/;
const unlayer = () => ({
  postcssPlugin: "marmot-unlayer",
  OnceExit(root) {
    root.walkAtRules("layer", (rule) => {
      if (!LAYERS.test(rule.params.trim())) return;
      if (rule.nodes) rule.replaceWith(rule.nodes);
      else rule.remove();
    });
  },
});
unlayer.postcss = true;

function tailwindPlugin(context, options) {
  return {
    name: "tailwind-plugin",
    configurePostCss(postcssOptions) {
      postcssOptions.plugins = [
        // The design system's packages resolve through their exports maps, which postcss-import
        // cannot read, and Tailwind resolves its own stylesheets; @tailwindcss/postcss inlines both.
        require("postcss-import")({
          filter: (path) => !path.startsWith("@marmotdata/") && !path.startsWith("tailwindcss"),
        }),
        // Lightning CSS runs the same way in development and in the build, and Docusaurus minifies.
        require("@tailwindcss/postcss")({ optimize: { minify: false } }),
        unlayer(),
        require("autoprefixer"),
      ];
      return postcssOptions;
    },
  };
}
module.exports = tailwindPlugin;
