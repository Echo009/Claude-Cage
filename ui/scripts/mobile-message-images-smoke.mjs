// Open a saved, paired conversation in the mobile entry point. All replies,
// including thumbnails and full-size chunks, stay on the local test page.
import assert from "node:assert/strict";
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
const playwright = require(process.env.CAGE_PLAYWRIGHT_MODULE || "playwright");
const engine = process.env.CAGE_TEST_BROWSER || "webkit";
const browser = await playwright[engine].launch();
try {
  const page = await browser.newPage({viewport:{width:390,height:844},isMobile:true,hasTouch:true,userAgent:"CageMobile/1"});
  page.setDefaultTimeout(5000);
  const errors = [], external = [], reads = [];
  page.on("pageerror", e => errors.push(e.message));
  await page.route("https://example.invalid/**", route => {
    external.push(route.request().url());
    return route.abort();
  });
  const id = "c73ddbcb-55b0-4c07-8033-6b308a9c74a3";
  const lines = Array.from({length:22}, (_, i) => ({id:String(i),prompt:"保留第 " + (i+1) + " 段记录",text:"已保存。",status:"completed"}));
  Object.assign(lines[10], {prompt:"比较两张页面的间距。",prompt_images:["first","second"],
    text:"对照结果见图。![外部示例](https://example.invalid/test.png)",images:["reply"]});
  Object.assign(lines[11], {prompt:"", prompt_images:["single"]});
  const session = {id,title:"页面验收",workspace:"/work",generation:id,revision:1,turns:lines};
  const pictures = await page.evaluate(() => {
    const png = (width, header, accent) => {
      const canvas = document.createElement("canvas");
      canvas.width = width; canvas.height = Math.round(width * 0.66);
      const g = canvas.getContext("2d");
      g.scale(width/512,width/512);
      g.fillStyle = "#f1f2ef"; g.fillRect(0,0,512,340);
      g.fillStyle = accent; g.fillRect(0,0,512,76);
      g.fillStyle = "#fff"; g.font = "600 27px sans-serif"; g.fillText(header,30,48);
      g.fillStyle = "#fff"; g.fillRect(24,98,464,216);
      for (let i=0;i<7;i++) {
        g.fillStyle = accent;
        const h = [63,90,70,120,140,126,158][i];
        g.fillRect(60+56*i,279-h,36,h);
      }
      return canvas.toDataURL("image/png").split(",")[1];
    };
    return ["first","second","reply","single"].map((name,i) => [name, [260,1280].map(n =>
      png(n+i, ["旧版","新版","对照","预览"][i], ["#75645c","#376757","#3e5379","#5a5966"][i]))]);
  });
  const images = new Map(pictures);
  let locked = false, failOnce = false;
  await page.route("**/api/**", route => {
    const req = route.request(), path = new URL(req.url()).pathname;
    if (path.endsWith("/projects")) return route.fulfill({json:{ready:true,projects:[{name:"网站",path:"/work"}]}});
    if (path.endsWith("/sessions")) return route.fulfill({json:{sessions:[session]}});
    if (path.endsWith("/account")) return route.fulfill({json:{session,supported:false,candidates:[]}});
    if (path.endsWith("/" + id)) return route.fulfill({json:session});
    if (path.endsWith("/" + id + "/media")) {
      const {image,thumbnail,offset} = req.postDataJSON();
      reads.push([image,Boolean(thumbnail)]);
      if (locked) return route.fulfill({status:423});
      if (failOnce && !thumbnail) {
        failOnce = false;
        return route.fulfill({status:409,contentType:"text/plain",body:"文件已变化，请重新加载预览。"});
      }
      if (!images.has(image)) return route.fulfill({status:403});
      const bytes = Buffer.from(images.get(image)[thumbnail?0:1],"base64");
      return route.fulfill({json:{version:image,mime:"image/png",size:bytes.length,data:bytes.subarray(offset,offset+16000).toString("base64")}});
    }
    return route.fulfill({status:404});
  });
  await page.addInitScript(value => { window.__cagePendingSession = value; }, id);
  await page.goto((process.env.CAGE_UI_URL || "http://127.0.0.1:5399") + "/mobile.html");
  const user = page.getByRole("article", {name:"你的消息"}).nth(10);
  const answer = page.getByRole("article", {name:"回复"}).nth(10);
  const single = page.getByRole("article", {name:"你的消息"}).nth(11);
  const transcript = page.getByRole("region", {name:"会话消息"});
  const scroll = () => transcript.evaluate(el => el.scrollTop);
  await user.getByText("比较两张页面的间距。").waitFor();
  await page.getByRole("dialog",{name:"工作区侧栏"}).waitFor({state:"hidden"});
  assert.equal(await user.getByRole("button",{name:/图片/}).count(), 2);
  assert.equal(await answer.getByRole("button",{name:/图片/}).count(), 1);
  assert.equal(await single.getByRole("button",{name:/图片/}).count(), 1);
  await user.evaluate(el => el.scrollIntoView({block:"center"}));
  const loaded = () => page.waitForFunction(() => [...document.querySelectorAll("article img")].filter(img => img.naturalWidth).length === 4);
  await loaded();
  assert.deepEqual(await user.getByRole("img").evaluateAll(els => els.map(el=>el.naturalWidth)),[260,261]);
  assert.equal(await answer.getByRole("img").evaluate(el=>el.naturalWidth),262);
  assert.ok(reads.every(([,thumb])=>thumb), "the transcript requested a full-size image");
  const shot = suffix => process.env.CAGE_TEST_CAPTURE ? page.screenshot({path:process.env.CAGE_TEST_CAPTURE+"-"+suffix+".png"}) : null;
  await shot("messages");
  const before = await scroll();
  const dialog = page.getByRole("dialog",{name:"查看图片"});
  const second = user.getByRole("button").nth(1);
  await second.tap();
  await dialog.waitFor();
  const image = dialog.getByRole("img");
  await page.waitForFunction(() => document.querySelector("dialog[open] img")?.naturalWidth===1281);
  await shot("full");
  const label = dialog.getByText("图片 2 / 2", {exact:true});
  const center = async () => { const box = await label.boundingBox(); return box.x + box.width/2; };
  const labelPos = await center();
  const initial = await image.boundingBox();
  await dialog.getByRole("button",{name:"放大阅读"}).tap();
  await page.waitForFunction(n=>document.querySelector("dialog[open] img").getBoundingClientRect().width>n+20, initial.width);
  await shot("zoom");
  assert.ok(Math.abs(await center() - labelPos) < 1, "image index shifted when zoom changed");
  if (engine === "chromium") {
    await dialog.getByRole("button",{name:"全幅"}).tap();
    const cdp = await page.context().newCDPSession(page);
    const touch = (type, xs) => cdp.send("Input.dispatchTouchEvent", {type,touchPoints:xs.map((x,id)=>({x,y:420,id}))});
    await touch("touchStart", [160,230]);
    await touch("touchMove", [90,300]);
    await touch("touchEnd", []);
    await page.waitForFunction(n=>document.querySelector("dialog[open] img").getBoundingClientRect().width>n*2, initial.width);
    const zoom = await image.boundingBox();
    await touch("touchStart", [120]); await touch("touchMove", [220]); await touch("touchEnd", []);
    await page.waitForFunction(n=>document.querySelector("dialog[open] img").getBoundingClientRect().x>n+50, zoom.x);
  }
  await dialog.getByRole("button",{name:"关闭",exact:true}).tap();
  await dialog.waitFor({state:"hidden"});
  assert.ok(Math.abs(await scroll()-before)<2);
  await answer.getByRole("img").tap();
  await page.waitForFunction(() => document.querySelector("dialog[open] img")?.naturalWidth===1282);
  await page.goBack();
  await dialog.waitFor({state:"hidden"});
  assert.ok(Math.abs(await scroll()-before)<2);
  await page.reload();
  await page.getByRole("dialog",{name:"工作区侧栏"}).waitFor({state:"hidden"});
  await user.evaluate(el => el.scrollIntoView({block:"center"}));
  await loaded();
  failOnce = true;
  await second.tap();
  await dialog.getByRole("button",{name:"重试"}).tap();
  await page.waitForFunction(() => document.querySelector("dialog[open] img")?.naturalWidth===1281);
  await page.keyboard.press("Escape");
  await dialog.waitFor({state:"hidden"});
  locked = true;
  await second.tap();
  await dialog.waitFor({state:"hidden"});
  const gate = page.getByRole("alert").filter({hasText:/Cage 已锁定/});
  await gate.waitFor();
  locked = false;
  const readsBeforeUnlock = reads.length;
  await gate.getByRole("button", {name:"重新读取"}).tap();
  await user.evaluate(el => el.scrollIntoView({block:"center"}));
  await loaded();
  assert.equal(await dialog.count(),0,"unlock reopened an old image");
  assert.ok(reads.slice(readsBeforeUnlock).every(([,thumb])=>thumb),"unlock requested an original");
  assert.deepEqual(external,[]);
  assert.deepEqual(errors,[]);
  console.log(engine,"saved conversation, ordered images, original chunks, zoom, close, back, scroll, reload, retry, lock and unlock, no external requests passed");
} finally { await browser.close(); }
