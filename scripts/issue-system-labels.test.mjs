import test from 'node:test';
import assert from 'node:assert/strict';
import {
  issueLabelsFromContent,
  platformLabelsFromTitle,
  runIssueSystemLabels,
  systemLabelsFromBody,
  typeLabelsFromTitle,
} from './issue-system-labels.mjs';

test('reads platform dropdowns including mobile and ignores unrelated sections', () => {
  const body = [
    '### 问题描述与实际表现',
    '',
    '在 Windows 上也见过，Linux 没试',
    '',
    '### 涉及平台',
    '',
    'macOS, 移动端（iOS / Android）',
    '',
    '### 系统版本与架构',
    '',
    'macOS 26.4 arm64 + iOS 18，内置 Debian 13 环境',
    '',
    '### 复现步骤',
    '',
    '打开 Windows 电脑',
  ].join('\n');
  assert.deepEqual(systemLabelsFromBody(body), ['macOS', '移动端']);
});

test('reads legacy host fields while ignoring guest fields', () => {
  const body = '### 主机系统\n\nmacOS\n\n### 客机系统\n\nLinux\n\n### 客机版本与架构\n\nUbuntu 24.04 arm64';
  assert.deepEqual(systemLabelsFromBody(body), ['macOS']);
  assert.deepEqual(
    systemLabelsFromBody('### 主机与客机系统\r\n\r\n主机：Windows 11 24H2 x64\r\n客机：Debian 13\r\n两边都装了 macOS 风格主题\r\n'),
    ['Windows'],
  );
});

test('reads multi-select answers, free-text version fallbacks, and all-platform keywords', () => {
  assert.deepEqual(systemLabelsFromBody('### 涉及平台\n\nmacOS, Windows, Linux\n'), ['macOS', 'Windows', 'Linux']);
  assert.deepEqual(systemLabelsFromBody('### 涉及平台\n\n不涉及或不确定\n'), []);
  assert.deepEqual(systemLabelsFromBody('### 运行平台与系统版本\n\nAndroid 15 手机\n'), ['移动端']);
  assert.deepEqual(systemLabelsFromBody('### 系统版本与架构\n\nUbuntu 24.04 x86_64\n'), ['Linux']);
  assert.deepEqual(systemLabelsFromBody('### 涉及平台\n\n全部平台\n'), ['macOS', 'Windows', 'Linux']);
  assert.deepEqual(systemLabelsFromBody('### 涉及平台\n\n全部平台（含移动端）\n'), ['macOS', 'Windows', 'Linux', '移动端']);
  assert.deepEqual(systemLabelsFromBody('### 涉及平台\n\n全端\n'), ['macOS', 'Windows', 'Linux', '移动端']);
  assert.deepEqual(systemLabelsFromBody('没有表单标题的正文，提到 macOS 与 Android'), []);
  assert.deepEqual(systemLabelsFromBody(null), []);
});

test('extracts type and platform labels from leading title brackets', () => {
  assert.deepEqual(typeLabelsFromTitle('[Bug][Windows] 启动失败'), ['bug']);
  assert.deepEqual(typeLabelsFromTitle('[Feature] 支持本地局域网访问'), ['enhancement']);
  assert.deepEqual(typeLabelsFromTitle('【功能建议】SSH 远程连接支持别名'), ['enhancement']);
  assert.deepEqual(typeLabelsFromTitle('[Docs] 更新 Linux 文档'), ['documentation']);
  assert.deepEqual(typeLabelsFromTitle('[Question] 如何在 iOS 上构建'), ['question']);
  assert.deepEqual(typeLabelsFromTitle('[Contribution][macOS] 修复构建脚本'), ['contribution']);
  assert.deepEqual(typeLabelsFromTitle('没有前缀的标题，提到 [Bug]'), []);

  assert.deepEqual(platformLabelsFromTitle('[Bug][v0.2.0-rc][macOS] 初始化失败'), ['macOS']);
  assert.deepEqual(platformLabelsFromTitle('[Bug][Windows build] zlib1.dll 冲突'), ['Windows']);
  assert.deepEqual(platformLabelsFromTitle('[Linux] Ubuntu 24.04 说明缺失'), ['Linux']);
  assert.deepEqual(platformLabelsFromTitle('[Bug][Android] 扫码后显示已锁定'), ['移动端']);
  assert.deepEqual(platformLabelsFromTitle('[Feature][iOS] 改善扫码识别'), ['移动端']);
  assert.deepEqual(platformLabelsFromTitle('[Bug][v0.1.7][Debian 13] 内置环境问题不误标 Linux'), []);
  assert.deepEqual(platformLabelsFromTitle('[Bug][macOS 原生客机/v0.1.8] 仅忽略客机标签'), []);
});

test('combines body and title fallback without overriding existing maintainer choices', () => {
  assert.deepEqual(
    issueLabelsFromContent({
      title: '[Bug][Windows] 用户目录含中文时初始化失败',
      body: '直接通过 CLI 提交，没有表单标题。',
      currentLabels: [],
    }),
    ['bug', 'Windows'],
  );
  // Body platform fields take precedence over title brackets.
  assert.deepEqual(
    issueLabelsFromContent({
      title: '[Bug][macOS] 代理健康检查问题',
      body: '### 涉及平台\n\nmacOS, Linux',
      currentLabels: [],
    }),
    ['bug', 'macOS', 'Linux'],
  );
  // Existing type label is preserved and not duplicated with another type label.
  assert.deepEqual(
    issueLabelsFromContent({
      title: '[Feature][iOS] 改进界面',
      body: '',
      currentLabels: ['question'],
    }),
    ['移动端'],
  );
  // Title-only mode (edits/reopens) does not re-scan body or add platform when one already exists.
  assert.deepEqual(
    issueLabelsFromContent({
      title: '[Bug][Windows] 修复问题',
      body: '### 涉及平台\n\nmacOS, Linux',
      currentLabels: ['macOS'],
      titleOnly: true,
    }),
    ['bug'],
  );
  assert.deepEqual(
    issueLabelsFromContent({
      title: '[Bug][Windows] 修复问题',
      body: '### 涉及平台\n\nmacOS',
      currentLabels: [],
      titleOnly: true,
    }),
    ['bug', 'Windows'],
  );
});

function setup(issue) {
  const calls = [];
  const request = async (method, path, token, body) => {
    calls.push({ method, path, token, body });
    return method === 'GET' ? { status: 200, data: issue } : { status: 200, data: [] };
  };
  return { calls, options: { repository: 'owner/project', number: 42, token: 'issue-token', request } };
}

test('adds only the labels the issue does not have yet', async () => {
  const { calls, options } = setup({
    title: '[Bug] 手机扫码后无法连接',
    body: '### 涉及平台\n\nmacOS, 移动端（iOS / Android）',
    labels: [{ name: 'bug' }, { name: 'macOS' }],
  });
  assert.deepEqual(await runIssueSystemLabels(options), { status: 'labeled', labels: ['移动端'] });
  assert.deepEqual(calls[1], {
    method: 'POST',
    path: '/repos/owner/project/issues/42/labels',
    token: 'issue-token',
    body: { labels: ['移动端'] },
  });
});

test('adds CLI title-prefix type and platform labels when body has no platform heading', async () => {
  const { calls, options } = setup({
    title: '[Bug][Windows] 串口绑定失败',
    body: '复现步骤：直接打开应用',
    labels: [],
  });
  assert.deepEqual(await runIssueSystemLabels(options), { status: 'labeled', labels: ['bug', 'Windows'] });
  assert.deepEqual(calls[1], {
    method: 'POST',
    path: '/repos/owner/project/issues/42/labels',
    token: 'issue-token',
    body: { labels: ['bug', 'Windows'] },
  });
});

test('leaves issues without recognised labels and pull requests untouched', async () => {
  const plain = setup({ title: '普通讨论', body: '### 文档位置\n\nREADME.md', labels: [] });
  assert.deepEqual(await runIssueSystemLabels(plain.options), { status: 'unchanged', labels: [] });
  const pull = setup({ title: '[Bug][macOS] PR', body: '### 涉及平台\n\nmacOS', labels: [], pull_request: {} });
  assert.deepEqual(await runIssueSystemLabels(pull.options), { status: 'skipped', labels: [] });
  assert.equal(plain.calls.length + pull.calls.length, 2);
});

test('rejects invalid input and failed requests', async () => {
  const { options } = setup({ title: '', body: '', labels: [] });
  await assert.rejects(runIssueSystemLabels({ ...options, number: '1/../2' }), /正整数/);
  await assert.rejects(runIssueSystemLabels({ ...options, token: '' }), /GITHUB_TOKEN/);
  await assert.rejects(runIssueSystemLabels({ ...options, request: async () => ({ status: 404 }) }), /HTTP 404/);
});
