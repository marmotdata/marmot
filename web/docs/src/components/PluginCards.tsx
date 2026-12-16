import React, { useState } from "react";
import { Icon } from "@iconify/react";
import Link from "@docusaurus/Link";
import useDocusaurusContext from "@docusaurus/useDocusaurusContext";
import { useDocsVersionCandidates } from "@docusaurus/plugin-content-docs/client";
import { plugins, type Plugin } from "../data/plugins";

// The plugin list in released docs (0.8 to 0.10), which links each plugin to its page there; the data lives in src/data/plugins.ts.
const listed = plugins.filter((plugin) => plugin.docId);

function PluginIcon({ plugin, isDarkTheme }: { plugin: Plugin; isDarkTheme: boolean }) {
  if (plugin.useLocalIcon) {
    const ext = plugin.icon.includes('.') ? '' : '.svg';
    const useDark = isDarkTheme && plugin.hasDarkIcon;
    const iconSrc = useDark ? `/img/dark-${plugin.icon}${ext}` : `/img/${plugin.icon}${ext}`;
    return <img src={iconSrc} alt={`${plugin.name} icon`} className="w-8 h-8" />;
  }

  return (
    <Icon
      icon={plugin.icon}
      className={`w-8 h-8 ${plugin.name === "Kafka" || plugin.name === "Kafka Connect" ? "kafka-icon" : ""}`}
    />
  );
}

export default function PluginCards(): JSX.Element {
  const [search, setSearch] = useState("");
  const { siteConfig } = useDocusaurusContext();
  const versionCandidates = useDocsVersionCandidates("default");

  const resolveHref = (docId: string): string => {
    for (const version of versionCandidates) {
      const doc = version.docs.find((d) => d.id === docId);
      if (doc) return doc.path;
    }
    return "#";
  };

  // Check for dark theme
  const isDarkTheme = typeof document !== "undefined" &&
    document.documentElement.getAttribute("data-theme") === "dark";

  const filteredPlugins = listed.filter(
    (plugin) =>
      plugin.name.toLowerCase().includes(search.toLowerCase()) ||
      plugin.description.toLowerCase().includes(search.toLowerCase())
  );

  return (
    <div className="mt-6">
      <div className="relative mb-5">
        <Icon
          icon="mdi:magnify"
          className="absolute left-3 top-1/2 -translate-y-1/2 w-4 h-4 text-gray-400 dark:text-gray-500"
        />
        <input
          type="text"
          placeholder="Search plugins..."
          value={search}
          onChange={(e) => setSearch(e.target.value)}
          className="w-full pl-9 pr-4 py-2 text-sm bg-white dark:bg-gray-900 border border-gray-200 dark:border-gray-700 rounded-lg text-gray-900 dark:text-white placeholder-gray-400 dark:placeholder-gray-500 focus:outline-none focus:border-[var(--ifm-color-primary)] focus:ring-1 focus:ring-[var(--ifm-color-primary)] transition-colors"
        />
      </div>

      {filteredPlugins.length === 0 ? (
        <div className="text-center py-8 text-gray-500 dark:text-gray-400">
          No plugins found matching "{search}"
        </div>
      ) : (
        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4">
          {filteredPlugins.map((plugin) => (
            <Link
              key={plugin.name}
              to={resolveHref(plugin.docId ?? "")}
              className="group block p-5 bg-gray-50 dark:bg-gray-800 rounded-xl border border-gray-200 dark:border-gray-700 hover:border-[var(--ifm-color-primary)] dark:hover:border-[var(--ifm-color-primary)] hover:shadow-lg transition-all no-underline"
            >
              <div className="flex items-start gap-4">
                <div className="flex-shrink-0 p-2 bg-white dark:bg-gray-900 rounded-lg border border-gray-200 dark:border-gray-700 group-hover:border-[var(--ifm-color-primary)] transition-colors">
                  <PluginIcon plugin={plugin} isDarkTheme={isDarkTheme} />
                </div>
                <div className="flex-1 min-w-0">
                  <h3 className="text-base font-semibold text-gray-900 dark:text-white m-0 group-hover:text-[var(--ifm-color-primary)] transition-colors">
                    {plugin.name}
                  </h3>
                  <p className="mt-1 text-sm text-gray-600 dark:text-gray-400 m-0 line-clamp-2">
                    {plugin.description}
                  </p>
                </div>
              </div>
            </Link>
          ))}
        </div>
      )}
    </div>
  );
}
