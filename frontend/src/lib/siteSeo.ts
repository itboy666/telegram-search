export type PublicSiteSEO = {
  site_name: string;
  site_description: string;
  seo_title?: string;
  seo_description?: string;
  seo_keywords?: string;
};

function meta(name: string) {
  return document.querySelector<HTMLMetaElement>(`meta[name="${name}"]`);
}

export function readSiteName() {
  return meta("starindex:site-name")?.content || "星索";
}

export function updatePageTitle(path: string, routeTitle: string) {
  const name = readSiteName();
  document.title =
    path === "/"
      ? meta("starindex:seo-title")?.content || name
      : `${routeTitle} · ${name}`;
}

export function applyPublicSiteSEO(config: PublicSiteSEO) {
  const name = config.site_name.trim() || readSiteName();
  const fields = {
    "starindex:site-name": name,
    "starindex:seo-title": config.seo_title?.trim() || name,
    description:
      config.seo_description?.trim() || config.site_description.trim(),
    keywords: config.seo_keywords?.trim() || "",
  };
  for (const [key, value] of Object.entries(fields)) {
    const tag = meta(key);
    if (tag) tag.content = value;
  }
  return name;
}
