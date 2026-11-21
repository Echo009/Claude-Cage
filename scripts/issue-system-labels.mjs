import fs from 'node:fs/promises';
import { isMainModule } from './is-main-module.mjs';

const desktopPlatforms = ['macOS', 'Windows', 'Linux'];
const platforms = [
  ['macOS', /mac\s*os|macbook|\bmac\b|os\s*x/i],
  ['Windows', /windows|\bwin\s?1[01]\b/i],
  ['Linux', /linux|ubuntu|debian|fedora|centos|deepin|arch\s*linux/i],
  ['移动端', /移动端|手机端?|mobile|\bios\b|iphone|ipad|android|安卓/i],
];
const titlePlatforms = [
  ['macOS', /mac\s*os|macbook|\bmac\b|os\s*x/i],
  ['Windows', /windows|\bwin\s?1[01]\b/i],
  // Exclude bare "Debian" in title brackets because Cage's built-in environment is Debian 13.
  ['Linux', /linux|ubuntu|fedora|centos|deepin|arch\s*linux/i],
  ['移动端', /移动端|手机端?|mobile|\bios\b|iphone|ipad|android|安卓/i],
];
const everyDesktopPlatform = /全部桌面平台|所有桌面平台|桌面全平台|全部平台|所有平台|全平台/;
const everyPlatform = /所有客户端|全端/;

const typeTags = [
  ['contribution', /^(?:contribution|方案贡献)$/i],
  ['bug', /^(?:bug|问题反馈)$/i],
  ['enhancement', /^(?:feature|feat|enhancement|功能建议)$/i],
  ['documentation', /^(?:docs?|documentation|文档(?:问题)?)$/i],
  ['question', /^(?:question|使用咨询)$/i],
];
const typeLabelSet = new Set(typeTags.map(([name]) => name));
const platformLabelSet = new Set(platforms.map(([name]) => name));

function detectPlatforms(text, matchers = platforms) {
  const matched = new Set();
  if (everyPlatform.test(text)) {
    for (const [name] of matchers) matched.add(name);
    return [...matched];
  }
  if (everyDesktopPlatform.test(text)) {
    for (const name of desktopPlatforms) matched.add(name);
  }
  for (const [name, pattern] of matchers) {
    if (pattern.test(text)) matched.add(name);
  }
  return [...matched];
}

function leadingTitleTags(title) {
  const tags = [];
  let rest = String(title || '').trimStart();
  while (rest) {
    const match = rest.match(/^(?:\[([^\]]+)\]|【([^】]+)】)\s*/);
    if (!match) break;
    tags.push((match[1] ?? match[2]).trim());
    rest = rest.slice(match[0].length);
  }
  return tags;
}

export function typeLabelsFromTitle(title) {
  const labels = [];
  for (const tag of leadingTitleTags(title)) {
    for (const [label, pattern] of typeTags) {
      if (pattern.test(tag) && !labels.includes(label)) labels.push(label);
    }
  }
  return labels;
}

export function platformLabelsFromTitle(title) {
  const matched = new Set();
  for (const tag of leadingTitleTags(title)) {
    if (tag.includes('客机')) continue;
    for (const label of detectPlatforms(tag, titlePlatforms)) matched.add(label);
  }
  return [...matched];
}

// Issue forms render each field as "### label" followed by the answer. Issues
// written through the CLI or API reuse the same headings. Primary platform
// headings take precedence over version headings so mentioning the internal
// Debian environment in a version note does not add the Linux label.
export function systemLabelsFromBody(body) {
  let primary = '';
  let secondary = '';
  let heading = '';
  for (const line of String(body || '').split(/\r?\n/)) {
    const title = line.match(/^#{1,6}\s+(.*)$/);
    if (title) {
      heading = title[1];
      continue;
    }
    const isGuest = heading.includes('客机');
    const isHost = heading.includes('主机');
    const isPlatform = heading.includes('平台');
    const isSystem = heading.includes('系统');
    const isVersion = heading.includes('版本');

    if (isHost && isGuest) {
      // Legacy shared field lists each side on its own "主机：" / "客机：" line.
      if (/^\s*(?:[-*]\s*)?主机/.test(line)) primary += `${line}\n`;
      continue;
    }
    if (isGuest) continue;
    if (isPlatform || (isHost && !isVersion) || (isSystem && !isVersion)) {
      primary += `${line}\n`;
    } else if (isVersion && (isHost || isSystem)) {
      secondary += `${line}\n`;
    }
  }
  const fromPrimary = detectPlatforms(primary);
  return fromPrimary.length ? fromPrimary : detectPlatforms(secondary);
}

export function issueLabelsFromContent({ title = '', body = '', currentLabels = [], titleOnly = false } = {}) {
  const current = new Set(currentLabels);
  const next = [];
  const add = label => {
    if (!current.has(label) && !next.includes(label)) next.push(label);
  };

  // Only add a type label from the title prefix if the issue does not already have one.
  const hasType = [...current].some(label => typeLabelSet.has(label));
  if (!hasType) {
    for (const label of typeLabelsFromTitle(title)) add(label);
  }

  const hasPlatform = [...current].some(label => platformLabelSet.has(label));
  if (titleOnly) {
    // On title edits/reopens, only fill platform labels from title brackets if none exist yet.
    if (!hasPlatform) {
      for (const label of platformLabelsFromTitle(title)) add(label);
    }
    return next;
  }

  const fromBody = systemLabelsFromBody(body);
  const fromPlatforms = fromBody.length ? fromBody : (hasPlatform ? [] : platformLabelsFromTitle(title));
  for (const label of fromPlatforms) add(label);
  return next;
}

async function githubRequest(method, path, token, body) {
  const response = await fetch(`${process.env.GITHUB_API_URL || 'https://api.github.com'}${path}`, {
    method,
    headers: {
      Accept: 'application/vnd.github+json',
      Authorization: `Bearer ${token}`,
      'X-GitHub-Api-Version': '2022-11-28',
      ...(body ? { 'Content-Type': 'application/json' } : {}),
    },
    body: body ? JSON.stringify(body) : undefined,
    signal: AbortSignal.timeout(30_000),
  });
  const text = await response.text();
  return { status: response.status, data: text ? JSON.parse(text) : undefined };
}

export async function runIssueSystemLabels({ repository, number, token, titleOnly = false, request = githubRequest }) {
  number = String(number);
  if (!/^[1-9]\d*$/.test(number)) throw new Error('Issue 编号必须为正整数。');
  if (!/^[\w.-]+\/[\w.-]+$/.test(repository)) throw new Error('仓库名称无效。');
  if (!token) throw new Error('缺少 GITHUB_TOKEN，无法添加标签。');
  const path = `/repos/${repository}/issues/${number}`;
  const issue = await request('GET', path, token);
  if (issue.status !== 200) throw new Error(`GitHub API GET ${path} 失败（HTTP ${issue.status}）。`);
  if (issue.data.pull_request) return { status: 'skipped', labels: [] };
  const current = issue.data.labels.map(label => typeof label === 'string' ? label : label.name);
  // Only add: labels a maintainer set or corrected by hand stay as they are.
  const labels = issueLabelsFromContent({
    title: issue.data.title,
    body: issue.data.body,
    currentLabels: current,
    titleOnly,
  });
  if (!labels.length) return { status: 'unchanged', labels };
  const added = await request('POST', `${path}/labels`, token, { labels });
  if (added.status !== 200) throw new Error(`GitHub API POST ${path}/labels 失败（HTTP ${added.status}）。`);
  return { status: 'labeled', labels };
}

if (isMainModule(import.meta.url)) {
  try {
    const event = JSON.parse(await fs.readFile(process.env.GITHUB_EVENT_PATH, 'utf8'));
    const isIssuesEvent = process.env.GITHUB_EVENT_NAME === 'issues';
    if (isIssuesEvent && event.action === 'edited' && !event.changes?.title) {
      console.log(JSON.stringify({ status: 'unchanged', labels: [] }));
    } else {
      const result = await runIssueSystemLabels({
        repository: process.env.GITHUB_REPOSITORY,
        number: event.issue?.number ?? event.inputs?.issue_number,
        token: process.env.GITHUB_TOKEN,
        titleOnly: isIssuesEvent && (event.action === 'edited' || event.action === 'reopened'),
      });
      console.log(JSON.stringify(result));
    }
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
