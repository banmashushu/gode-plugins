(() => {
  "use strict";
  const $ = id => document.getElementById(id);
  const svg = $("drawing"), board = $("board");
  const W = 166, H = 66, limit = 8000;
  const names = {start:"开始", step:"步骤", decision:"判断", note:"等待", end:"完成"};
  let state, data, active = "", link = null, connecting = false;
  const drafts = new Map();
  let adding = false;
  let lastNode = "", lastPress = 0;
  let scale = 1, pan = {x:0, y:0}, fitMode = true, drag, pending = false;
  const clamp = (n, a, b) => Math.max(a, Math.min(n, b));
  const node = id => data.nodes.find(n => n.id === id);
  const disabled = () => !state || state.readOnly || state.busy || pending;
  const clip = (text, count) => Array.from(text).length <= count ? text : Array.from(text).slice(0,count-1).join("")+"…";
  const point = (x,y) => ({x:(x-pan.x)/scale,y:(y-pan.y)/scale});
  let rememberTimer;
  function remember() {
    clearTimeout(rememberTimer);
    rememberTimer = setTimeout(() => {
      if (data && !drag) window.gode.setViewState?.({scale, pan, fitMode, active, link});
    }, 90);
  }
  function draw(parent, tag, attrs, text) {
    const item = document.createElementNS("http://www.w3.org/2000/svg", tag);
    for (const [k,v] of Object.entries(attrs)) item.setAttribute(k, String(v));
    if (text !== undefined) item.textContent = text;
    parent.append(item);
    return item;
  }
  function camera() {
    const matrix = "translate("+pan.x+" "+pan.y+") scale("+scale+")";
    $("world").setAttribute("transform",matrix);
    $("grid").setAttribute("patternTransform","translate("+pan.x+" "+pan.y+") scale("+clamp(scale,0.55,1.7)+")");
    $("zoomLevel").textContent = Math.round(scale*100)+"%";
    remember();
  }
  function fit() {
    fitMode = true;
    if (!data || !data.nodes.length) {pan={x:0,y:0};scale=1;camera();return;}
    const all=data.nodes;
    const x0=Math.min(...all.map(n=>n.x)), x1=Math.max(...all.map(n=>n.x+W));
    const y0=Math.min(...all.map(n=>n.y)), y1=Math.max(...all.map(n=>n.y+H));
    scale=clamp(Math.min((board.clientWidth-72)/(x1-x0),(board.clientHeight-130)/(y1-y0)),.025,1.26);
    pan={x:(board.clientWidth-(x1+x0)*scale)/2,y:(board.clientHeight-10-(y1+y0)*scale)/2};
    camera();
  }
  function zoom(next,x=board.clientWidth/2,y=board.clientHeight/2){
    fitMode=false;
    const at=point(x,y);
    scale=clamp(next,.025,3);
    pan={x:x-at.x*scale,y:y-at.y*scale};camera();
  }
  function connector(a,b) {
    const dx=b.x-a.x,dy=b.y-a.y,sx=Math.sign(dx),sy=Math.sign(dy);
    let x0=a.x+W/2,y0=a.y+H/2,x1=b.x+W/2,y1=b.y+H/2;
    let p,q;
    if (Math.abs(dx)>W && Math.abs(dy)>H*1.6) {
      x0+=sx*W/2;
      y1-=sy*(H/2+4);
      p=[x0+(x1-x0)*.8,y0];q=[x1,y0+(y1-y0)*.25];
    } else if(Math.abs(dx)/W>Math.abs(dy)/H) {
      x0+=sx*W/2;x1-=sx*(W/2+4);
      p=[(x0+x1)/2,y0];q=[(x0+x1)/2,y1];
    }else{
      y0+=sy*H/2;y1-=sy*(H/2+4);
      p=[x0,(y0+y1)/2];q=[x1,(y0+y1)/2];
    }
    return {
      path:"M"+x0+" "+y0+" C"+p.join(" ")+" "+q.join(" ")+" "+x1+" "+y1,
      x:(x0+3*p[0]+3*q[0]+x1)/8+(dx===0?14:0),
      y:(y0+3*p[1]+3*q[1]+y1)/8+(dx===0?3:-9)
    };
  }
  function edges(){
    $("edges").replaceChildren();
    data.edges.forEach((e,i)=>{
      const line=connector(node(e.from),node(e.to));
      const g=draw($("edges"),"g",{class:"edge"+(link===i?" selected":""),"data-edge":i});
      draw(g,"path",{d:line.path,class:"hit"});
      draw(g,"path",{d:line.path,class:"line","marker-end":"url(#arrow)"});
      if(e.label)draw(g,"text",{x:line.x,y:line.y,"text-anchor":"middle"},clip(e.label,12));
    });
  }
  function nodes(){
    $("nodes").replaceChildren();
    for (const n of data.nodes){
      const g=draw($("nodes"),"g",{class:"node "+n.kind+(active===n.id?" selected":""),transform:"translate("+n.x+" "+n.y+")","data-id":n.id,role:"button","aria-label":n.label,tabindex:0});
      draw(g,"title",{},n.label);
      draw(g,"rect",{width:W,height:H,rx:13,class:"box"});
      draw(g,"rect",{x:13,y:15,width:36,height:36,rx:10,class:"mark"});
      draw(g,"use",{x:21.5,y:23.5,width:19,height:19,class:"glyph",href:"#"+n.kind});
      draw(g,"text",{x:60,y:26,class:"category"},names[n.kind]);
      const caption=draw(g,"text",{x:60,y:46,class:"caption"},clip(n.label,16));
      if(caption.getComputedTextLength()>94){
        let chars=Array.from(n.label).slice(0,15);
        while(chars.length>1&&caption.getComputedTextLength()>94){chars.pop();caption.textContent=chars.join("")+"…";}
      }
      if(active===n.id&&!state.readOnly){
        for(const x of [0,W])draw(g,"circle",{cx:x,cy:H/2,r:4,class:"port"});
      }
    }
  }
  // Focus alone is not an edit. A toolbar undo can finish after the user
  // returns focus to the input. Preserve only actual drafts and IME input.
  function syncText(id, value) {
    const field = $(id);
    if (!pending && !state.busy && !drafts.has(id) && field.value !== value) field.value = value;
  }
  function clearDraft(id) {
    drafts.delete(id);
    window.gode.setDraft?.(drafts.size > 0);
  }
  function currentText(id, target) {
    return id === "title" ? data.title : node(target)?.label;
  }
  function reconcileDrafts() {
    for (const [id, draft] of drafts) {
      const value = currentText(id, draft.target);
      if (!state.busy && draft.submitted !== undefined && value === draft.submitted) {
        clearDraft(id);
        continue;
      }
      if (draft.submitted === undefined && value !== draft.original) draft.conflict = true;
      if (!state.busy && draft.submitted !== undefined) {
        delete draft.submitted;
        if (value !== draft.original) draft.conflict = true;
      }
    }
    if (drafts.size) window.gode.setDraft?.(true);
  }
  function controls() {
    if(!data)return;
    const n=node(active);
    $("count").textContent=data.nodes.length+" 个节点  ·  "+data.edges.length+" 条连线";
    document.querySelector(".actions").hidden=state.readOnly;
    $("readonly").hidden=!state.readOnly;
    $("create").disabled=disabled()||data.nodes.length>=200;
    $("connect").disabled=disabled()||data.nodes.length<2;
    $("connect").setAttribute("aria-pressed",String(connecting));
    $("delete").disabled=disabled()||(!n&&link===null);
    $("title").disabled=false;
    $("title").readOnly=disabled();
    syncText("title",data.title);
    const editingLabel = drafts.has("label");
    $("inspector").hidden=(!n||connecting)&&!editingLabel;
    $("kind").disabled=disabled()||!n||editingLabel;
    $("label").readOnly=disabled();
    if(n){
      syncText("label",n.label);
      $("kind").value=n.kind;
    }
    $("empty").hidden=!!data.nodes.length;
    if(state.readOnly)$("empty").textContent="空白画布";
    $("hint").textContent=state.readOnly?"只读 · 拖动空白处平移":connecting?(n?"选择目标节点，Esc 取消":"选择起始节点，Esc 取消"):
      (pending||state.busy)?"正在更新…":n?"拖动移动 · 方向键微调 · 双击改名":link!==null?"已选择连线 · Delete 删除":"拖动节点调整位置 · 拖动空白处平移";
    if ([...drafts.values()].some(d => d.conflict)) {
      $("hint").textContent = "编辑目标已变化。请复制草稿后按 Esc 取消";
    }
  }
  function render(){edges();nodes();controls();remember();}
  async function send(op) {
    if(disabled())return;
    pending=true;
    adding=op.op==="add";
    controls();
    let accepted=false;
    try{accepted=await window.gode.postMessage(op);}catch{}
    if(!accepted){
      pending=false;adding=false;
      for (const d of drafts.values()) delete d.submitted;
      data=structuredClone(state.data);render();
      window.gode.setDraft?.(drafts.size > 0);
      $("hint").textContent="操作未提交，请重试";
    } else if (drafts.size) window.gode.setDraft?.(true);
  }
  function select(id) {
    if(drafts.has("label"))return;
    if(connecting&&active&&id&&id!==active){
      const from=active;connecting=false;active=id;
      send({op:"connect",id:from,to:id});
    }else active=id;
    link=null;render();
  }
  function remove(){
    if(disabled())return;
    if(active)send({op:"delete",id:active});
    else if(link!==null&&data.edges[link]){
      const {from,to}=data.edges[link];send({op:"disconnect",id:from,to});
    }
    active="";link=null;connecting=false;controls();
  }
  function add(){
    if(disabled())return;
    const xy=point(board.clientWidth/2,board.clientHeight/2);
    let x=clamp(Math.round(xy.x-W/2),0,limit),y=clamp(Math.round(xy.y-H/2),0,limit);
    for(let i=0;i<12&&data.nodes.some(n=>Math.abs(n.x-x)<W+14&&Math.abs(n.y-y)<H+14);i++){
      y+=H+24;
      if(y>limit){y=0;x=clamp(x+W+12,0,limit);}
    }
    connecting=false;fitMode=true;
    send({op:"add",x,y});
  }
  svg.addEventListener("pointerdown",e=>{
    if(!data||e.button!==0||drag)return;
    const g=e.target.closest("[data-id]"),edge=e.target.closest("[data-edge]");
    svg.focus();
    if(drafts.has("label")||pending)return;
    if(g){
      const id=g.dataset.id;
      if(connecting){select(id);return;}
      const n=node(id);
      // The SVG group is replaced when selection changes. Track clicks
      // by node identity rather than relying on the old DOM target.
      const doubleClick=active===id&&lastNode===id&&e.timeStamp-lastPress<400;
      lastNode=id;lastPress=e.timeStamp;
      select(id);
      if(doubleClick&&!state.readOnly){$("label").focus();$("label").select();return;}
      if(disabled())return;
      drag={id,x:n.x,y:n.y,sx:e.clientX,sy:e.clientY,pointer:e.pointerId};
    }else if(edge){
      active="";link=Number(edge.dataset.edge);connecting=false;render();return;
    }else{
      connecting=false;select("");
      drag={x:pan.x,y:pan.y,sx:e.clientX,sy:e.clientY,pointer:e.pointerId};
    }
    svg.setPointerCapture(e.pointerId);svg.classList.add("grabbing");
  });
  function move(e){
    if(!drag||e.pointerId!==drag.pointer)return;
    const dx=e.clientX-drag.sx,dy=e.clientY-drag.sy;
    if(Math.abs(dx)+Math.abs(dy)<3&&!drag.moved)return;
    if(drag.id&&!drag.moved)window.gode.setDraft?.(true);
    drag.moved=true;fitMode=false;lastNode="";
    if(!drag.id){pan={x:drag.x+dx,y:drag.y+dy};camera();return;}
    const n=node(drag.id);
    if(!n)return;
    n.x=clamp(Math.round(drag.x+dx/scale),0,limit);
    n.y=clamp(Math.round(drag.y+dy/scale),0,limit);
    const g=$("nodes").querySelector('[data-id="'+n.id+'"]');
    if(g)g.setAttribute("transform","translate("+n.x+" "+n.y+")");
    edges();
  }
  function release(cancelled=false){
    const old=drag;drag=null;svg.classList.remove("grabbing");
    if(!old)return;
    if(svg.hasPointerCapture(old.pointer))svg.releasePointerCapture(old.pointer);
    remember();
    if(!old.id||!old.moved)return;
    const n=node(old.id);
    if(!n)return;
    if(cancelled){n.x=old.x;n.y=old.y;window.gode.setDraft?.(false);render();return;}
    send({op:"move",id:n.id,x:n.x,y:n.y});
  }
  svg.addEventListener("pointermove",move);
  svg.addEventListener("pointerup",e=>{if(drag&&e.pointerId===drag.pointer){move(e);release();}});
  svg.addEventListener("pointercancel",()=>release(true));
  svg.addEventListener("lostpointercapture",()=>release(true));
  svg.addEventListener("wheel",e=>{
    if(!data||drag)return;
    e.preventDefault();
    if(e.ctrlKey||e.metaKey){
      const rect=board.getBoundingClientRect();
      zoom(scale*Math.exp(-e.deltaY*.01),e.clientX-rect.left,e.clientY-rect.top);
    }else{fitMode=false;pan.x-=e.deltaX;pan.y-=e.deltaY;camera();}
  },{passive:false});
  window.addEventListener("keydown",e=>{
    if(!data||e.isComposing)return;
    if(e.target instanceof HTMLInputElement||e.target instanceof HTMLSelectElement){
      if(e.key==="Enter"){e.preventDefault();e.target.blur();}
      if(e.key==="Escape"){
        if(e.target.id==="label")e.target.value=node(active)?.label||"";
        if(e.target.id==="title")e.target.value=data.title;
        clearDraft(e.target.id);
        e.target.blur();
        controls();
      }
      return;
    }
    if(e.key==="Escape"){release(true);connecting=false;select("");return;}
    if(e.ctrlKey||e.metaKey||e.altKey)return;
    if(e.key==="Delete"||e.key==="Backspace"){e.preventDefault();remove();return;}
    if(e.key==="Enter"&&e.target.dataset.id){select(e.target.dataset.id);return;}
    const n=node(active);
    const delta={ArrowLeft:[-1,0],ArrowRight:[1,0],ArrowUp:[0,-1],ArrowDown:[0,1]}[e.key];
    if(delta&&n&&!disabled()){
      e.preventDefault();fitMode=false;
      const step=e.shiftKey?10:1;
      send({op:"move",id:n.id,x:clamp(n.x+step*delta[0],0,limit),y:clamp(n.y+step*delta[1],0,limit)});
    }
  });
  $("kind").onchange=()=>send({op:"kind",id:active,kind:$("kind").value});
  for (const id of ["title","label"]) {
    const field = $(id);
    // Capture the original node before the first keystroke. A later model
    // notification can change the selection or remove the node entirely.
    const begin = () => {
      if (!data || drafts.has(id)) return;
      const target = id === "label" ? active : "";
      drafts.set(id, {target, original: currentText(id, target)});
    };
    field.addEventListener("input", begin);
    field.addEventListener("compositionstart", begin);
    field.onchange = () => {
      const draft = drafts.get(id);
      if (disabled() || !draft) return;
      const current = currentText(id,draft.target);
      if (field.value === current) { clearDraft(id); controls(); return; }
      if (draft.conflict || current === undefined || current !== draft.original) {
        draft.conflict = true;
        window.gode.setDraft?.(true);
        controls();
        return;
      }
      draft.submitted = field.value;
      if (id==="title") send({op:"title",label:field.value});
      else send({op:"rename",id:draft.target,label:field.value});
    };
    field.addEventListener("blur",()=>{
      // Restoring the original value produces no change event.
      const draft = drafts.get(id);
      if (!pending && draft && field.value === currentText(id,draft.target)) {
        clearDraft(id);
        controls();
      }
    });
  }
  $("dismiss").onclick=()=>select("");
  $("create").onclick=add;
  $("delete").onclick=remove;
  $("connect").onclick=()=>{connecting=!connecting;link=null;render();};
  $("fitAll").onclick=fit;
  $("zoomIn").onclick=()=>zoom(scale*1.2);
  $("zoomOut").onclick=()=>zoom(scale/1.2);
  $("zoomLevel").onclick=()=>zoom(1);
  new ResizeObserver(()=>{if(fitMode)fit();}).observe(board);
  window.gode.subscribe(next=>{
    if(drag)release(true);
    const initial=!data,old=data;
    state=next;data=structuredClone(next.data);
    const saved=next.viewState;
    if(initial && saved && Number.isFinite(saved.scale) && Number.isFinite(saved.pan?.x) && Number.isFinite(saved.pan?.y)){
      active=node(saved.active)?saved.active:"";
      if(!active && Number.isInteger(saved.link) && data.edges[saved.link])link=saved.link;
      fitMode=saved.fitMode!==false;
      scale=clamp(saved.scale,.025,3);
      pan={x:saved.pan.x,y:saved.pan.y};
      camera();
    }
    document.documentElement.classList.toggle("dark",state.dark);
    reconcileDrafts();
    if(!state.busy)pending=false;
    if(!node(active))active="";
    if(adding&&old&&old.nodes.length<data.nodes.length&&!drafts.has("label"))active=data.nodes.at(-1).id;
    if(!state.busy)adding=false;
    if(link!==null&&old&&old.edges.length!==data.edges.length)link=null;
    if(fitMode)fit();
    render();
  });
})();
