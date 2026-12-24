import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const projects=["alpha", "beta", "a-long-project-title-with-uncommitted-work", "delta", "epsilon", "zeta", "eta"];
const {browser,page,state,errors} = await createWorkbench({
  beforeNavigate: async (_page, state) => {
    state.status.projects.push(...projects.map(name=>"/projects/"+name));
    state.status.ready = state.status.vm_running = true;
  },
});
try {
  page.setDefaultTimeout(6000);
  const header=page.locator(".browser-header-cell:visible");
  const strip=header.getByRole("tablist",{name:"文件编辑器"});
  const active=name=>strip.getByRole("tab",{name,exact:true,selected:true});
  const open=async name=>{
    await page.getByRole("button",{name:name+" 的操作",exact:true}).click();
    await Promise.all([
      page.waitForResponse(r=>r.url().endsWith("/browser/editor") && r.ok()),
      page.getByRole("menuitem",{name:"打开文件",exact:true}).click(),
    ]);
    await header.getByRole("button",{name:"恢复编辑器",exact:true}).waitFor();
  };
  await open("alpha");
  assert.equal(await strip.count(),0);
  await open("beta");
  assert.equal(state.tabs.filter(tab=>tab.kind==="editor").length,2);
  await active("beta").waitFor();
  const ids=state.tabs.map(tab=>tab.id);
  const first=state.tabs.find(tab=>tab.workspace==="/projects/alpha").id;
  const activate=action=>Promise.all([
    page.waitForResponse(r=>r.url().endsWith("/browser/activate") && r.ok()),action(),
  ]);
  const selected=async name=>{
    await active(name).waitFor();
    const id=state.tabs.find(tab=>tab.workspace==="/projects/"+name).id;
    assert.equal(state.active,id);
  };
  await activate(()=>strip.getByRole("tab",{name:"alpha",exact:true}).click());
  await selected("alpha");
  assert.equal(state.active,first);
  await activate(()=>active("alpha").press("ArrowRight"));
  await selected("beta");
  assert.ok(await active("beta").evaluate(el=>el===document.activeElement));
  await activate(()=>active("beta").press("Home"));
  await selected("alpha");
  await open("beta");
  await selected("beta");
  assert.deepEqual(state.tabs.map(tab=>tab.id),ids);
  const close=header.getByRole("button",{name:"关闭",exact:true});
  await close.click();
  const dialog=page.getByRole("dialog",{name:"关闭文件编辑器？"});
  await dialog.getByRole("button",{name:"取消"}).click();
  assert.equal(await strip.getByRole("tab").count(),2);
  await close.click();
  await dialog.getByRole("button",{name:"关闭编辑器"}).click();
  await strip.waitFor({state:"hidden"});
  assert.equal(state.tabs.find(tab=>tab.kind==="editor").id,first);
  for (const name of projects.slice(1)) {
    await open(name);
    await active(name).waitFor();
  }
  for(const width of [1280,650,375]){
    await page.setViewportSize({width,height:810});
    if (width===375) {
      await open("alpha");
      await header.getByRole("button",{name:"展开侧栏"}).waitFor();
      await activate(()=>strip.getByRole("tab",{name:"eta",exact:true}).click());
      await selected("eta");
    }
    await activate(()=>active("eta").press("Home"));
    await selected("alpha");
    await activate(()=>active("alpha").press("End"));
    await selected("eta");
    await page.waitForFunction(()=>{
      const current=document.querySelector(".browser-header-cell [role=tab][aria-selected=true]");
      const box=current.getBoundingClientRect(), list=current.parentElement.getBoundingClientRect();
      return box.left>=list.left-1 && box.right<=list.right+1;
    });
    assert.ok(await active("eta").evaluate(el=>{
      const {left,top,width,height}=el.getBoundingClientRect();
      return width>=32 && el.contains(document.elementFromPoint(left+width/2,top+height/2));
    }),"the active tab must be clickable, even beside the sidebar");
    assert.ok(await header.evaluate(el=>el.scrollWidth<=el.clientWidth+1));
    assert.ok(await close.evaluate(el=>el.getBoundingClientRect().right<=innerWidth+1));
    if (process.env.EDITOR_EVIDENCE) await page.screenshot({path:process.env.EDITOR_EVIDENCE+"-"+width+".png",animations:"disabled"});
  }
  assert.deepEqual(errors,[]);
  console.log("PASS editor tabs: two distinct editors, keyboard and pointer activation, reuse, cancel and close, overflow at three widths");
} finally {
  await browser.close();
}
