// Shared by all consoles. Sync with scripts/sync-suite.mjs in the gateway.
const products = {
  gateway: ['GW', '序衡 · AI 治理网关', 'AI Governance Gateway'],
  iam: ['ID', 'Agent IAM · 身份管理', 'Agent IAM'],
  octop: ['AG', 'Octop · 智能体平台', 'Octop Agents'],
  eac: ['EC', 'EAC · 企业连接', 'EAC Enterprise Connect'],
  akb: ['KB', 'AKB · 智能知识平台', 'AKB Knowledge'],
} as const;
type Product = keyof typeof products;

function configuredLinks(raw: string | undefined) {
  const links = new Map<Product, URL>();
  if (!raw) return links;
  let config;
  try {
    config = JSON.parse(raw);
  } catch {
    return links;
  }
  if (!config || typeof config !== 'object' || Array.isArray(config)) return links;
  for (const key of Object.keys(products) as Product[]) {
    const value = config[key];
    if (typeof value !== 'string' || !/^https:\/\/[^/?#@\s\\]+(?:\/[^?#\s\\]*)?$/i.test(value))
      continue;
    try {
      const url = new URL(value);
      if (!url.username && !url.password) links.set(key, url);
    } catch {
      // One invalid endpoint must not take down the console.
    }
  }
  return links;
}

export function suiteFor(current: Product, raw = import.meta.env.VITE_SUITE_LINKS) {
  const links = configuredLinks(raw);
  links.delete(current);
  return {
    enabled: links.size > 0,
    open(english = false) {
      if (!links.size || document.querySelector('dialog.suite-picker')) return;
      const modal = document.createElement('dialog');
      modal.className = 'suite-picker';
      const title = document.createElement('h2');
      title.id = 'suite-picker-title';
      title.textContent = english ? 'Switch platform' : '切换平台';
      modal.setAttribute('aria-labelledby', title.id);
      const close = document.createElement('button');
      close.type = 'button';
      close.textContent = '×';
      close.setAttribute('aria-label', english ? 'Close' : '关闭');
      close.onclick = () => modal.close();
      modal.onclick = (event) => {
        if (event.target !== modal) return;
        const r = modal.getBoundingClientRect();
        if (
          event.clientX < r.left ||
          event.clientX > r.right ||
          event.clientY < r.top ||
          event.clientY > r.bottom
        )
          modal.close();
      };
      const hint = document.createElement('p');
      hint.textContent = (english ? 'Current · ' : '当前 · ') + products[current][english ? 2 : 1];
      modal.append(title, close, hint);
      for (const [key, url] of links) {
        const link = document.createElement('a');
        link.href = url.href;
        link.target = '_blank';
        link.rel = 'noopener noreferrer';
        const badge = document.createElement('span');
        badge.textContent = products[key][0];
        badge.setAttribute('aria-hidden', 'true');
        const name = document.createElement('strong');
        name.textContent = products[key][english ? 2 : 1];
        const host = document.createElement('small');
        host.textContent = url.host;
        name.append(host);
        link.append(badge, name);
        modal.append(link);
      }
      const note = document.createElement('small');
      note.textContent = english
        ? 'Opens in a new tab. Sign-in may be required.'
        : '将在新标签页打开，可能需要重新登录。';
      modal.append(note);
      modal.onclose = () => modal.remove();
      document.body.append(modal);
      modal.showModal();
    },
  };
}
