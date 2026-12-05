import{$i as e,Dn as t,Na as n,Oa as r,Pa as i,Si as a,Ta as o,Yi as s,ba as c,bt as l,ca as u,ea as d,fa as f,ha as p,ia as m,kn as h,la as g,ta as _,wa as v}from"./store-W6inbfUx.js";import{S as y,V as b,_ as x,h as S,m as C,p as w}from"./tb-Dxg5cBP4.js";import{J as T,U as E}from"./media_api-BOaP5kl9.js";import{a as D,n as O,r as k}from"./OpenWithPlayer-BJawE1QX.js";var A=u(`<div style="position:absolute;top:calc(100% + 6px);left:0;z-index:1200;min-width:200px;max-height:340px;overflow-y:auto;padding:5px;border-radius:10px;box-shadow:0 12px 32px rgba(0,0,0,0.35)">`),j=u(`<div style=position:relative;display:inline-flex><style>
        .media-split-btn {
          appearance: none;
          -webkit-appearance: none;
          border: 0;
          margin: 0;
          background: transparent;
          color: #fff;
          font-family: inherit;
          font-size: 14px;
          font-weight: 600;
          line-height: 1.2;
          display: flex;
          align-items: center;
          justify-content: center;
          cursor: pointer;
          box-shadow: none;
          outline: none;
        }
        .media-split-btn:hover,
        .media-split-btn:focus,
        .media-split-btn:active {
          background: rgba(255, 255, 255, 0.1);
          box-shadow: none;
          outline: none;
        }
        .media-split-btn--main {
          gap: 8px;
          padding: 10px 18px;
        }
        .media-split-btn--caret {
          width: 26px;
          flex: 0 0 26px;
          padding: 0;
          border-left: 1px solid rgba(255, 255, 255, 0.22);
        }
      </style><div style=display:inline-flex;align-items:stretch;border-radius:8px;overflow:hidden;box-shadow:none><button class="media-split-btn media-split-btn--main"></button><button class="media-split-btn media-split-btn--caret"aria-label=选择播放器 title=选择播放器>`),M=u(`<span style=font-size:10px;opacity:0.8>（不支持）`),N=u(`<button style="width:100%;display:flex;align-items:center;gap:8px;padding:8px 10px;border:none;border-radius:7px;font-size:13px;text-align:left"><span style=flex:1>`),P=`media-play-target`,F=e=>{switch(e){case`browser`:return C;case`vlc`:return w;case`emby`:return y;default:return b}},I=e=>{let{colorMode:u}=a(),y=v(()=>u()===`dark`),b=()=>O(l()),C=(()=>{try{return localStorage.getItem(P)??`browser`}catch{return`browser`}})(),w=()=>[{id:`browser`,name:`浏览器播放`,browser:!0,disabled:!!e.browserUnsupported},...b().map(e=>({id:e.id,name:e.name,browser:!1,disabled:!1}))],[I,L]=r((e=>w().some(t=>t.id===e&&!t.disabled))(C)?C:w().find(e=>!e.browser&&!e.disabled)?.id??(e.browserUnsupported?``:`browser`)),[R,z]=r(!1),[B,V]=r(null),[H,U]=r(null),W=null,G,K=()=>b().find(e=>e.id===I()),q=()=>I()?I()===`browser`?e.browserUnsupported?`选择播放器`:`浏览器播放`:`播放器播放`:`选择播放器`,J=async()=>{if(e.path){let n=await E({path:e.path});return n.code!==200||!n.data?(t.error(n.message||`获取直链失败`),null):T(n.data.url)}if(!e.itemId)return t.error(`缺少媒体信息`),null;let n=await E({id:e.itemId,episode:e.episode});return n.code!==200||!n.data?(t.error(n.message||`获取直链失败`),null):T(n.data.url)},Y=async()=>{if(H())return H();try{let e=await(await fetch(`${h}/@emby/System/Info/Public`)).json();if(e?.Id)return U(String(e.Id)),String(e.Id)}catch{}return null},X=()=>{I()===`browser`||W||(W=I()===`emby`?Y().finally(()=>{W=null}):J().then(e=>(e&&V(e),e)).finally(()=>{W=null}))},Z=(t,n,r,i)=>{window.location.href=k(t,{durl:n,name:e.name??`media`,serverId:r,itemId:i})},Q=async()=>{if(I()===`browser`){if(e.browserUnsupported){t.error(e.unsupportedHint||`该文件无法在浏览器内播放，请选择本地播放器`),z(!0);return}e.onBrowserPlay();return}let n=K();if(!n){if(e.browserUnsupported){t.error(e.unsupportedHint||`没有可用的本地播放器，请先下载该文件`),z(!0);return}e.onBrowserPlay();return}if(n.id===`emby`){if(!e.itemId){t.error(`缺少媒体信息`);return}let r=H();if(r){Z(n.scheme,``,r,e.itemId);return}let i=await Y();if(!i){t.error(`无法获取 Emby 服务器 ID`);return}Z(n.scheme,``,i,e.itemId);return}let r=B();if(r){Z(n.scheme,r);return}let i=await J();i&&(V(i),Z(n.scheme,i))},$=n=>{let r=w().find(e=>e.id===n);if(!r||r.disabled)t.error(e.unsupportedHint||`该文件无法在浏览器内播放，请选择本地播放器`);else{L(n),V(null),z(!1);try{localStorage.setItem(P,n)}catch{}}};return i(()=>{let e=e=>{G&&!G.contains(e.target)&&z(!1)};document.addEventListener(`click`,e),n(()=>document.removeEventListener(`click`,e))}),(()=>{var e=j(),t=e.firstChild.nextSibling,n=t.firstChild,r=n.nextSibling,i=G;return typeof i==`function`?g(i,e):G=e,n.addEventListener(`focus`,X),n.addEventListener(`mouseenter`,X),n.$$click=Q,d(n,c(s,{get component(){return F(I())},size:17}),null),d(n,q,null),r.$$click=e=>{e.stopPropagation(),z(!R())},d(r,c(x,{size:15})),d(e,c(p,{get when(){return R()},get children(){var e=A();return d(e,c(f,{get each(){return w()},children:e=>(()=>{var t=N(),n=t.firstChild;return t.$$click=()=>$(e.id),d(t,c(s,{get component(){return F(e.id)},size:15}),n),d(n,()=>e.name),d(t,c(p,{get when(){return e.disabled},get children(){return M()}}),null),d(t,c(p,{get when(){return _(()=>I()===e.id)()&&!e.disabled},get children(){return c(S,{size:14})}}),null),o(n=>{var r=I()===e.id?y()?`rgba(255,255,255,0.08)`:`rgba(0,0,0,0.05)`:`transparent`,i=y()?`#e2e8f0`:`#1e293b`,a=e.disabled?`not-allowed`:`pointer`,o=e.disabled?.45:1;return r!==n.e&&m(t,`background`,n.e=r),i!==n.t&&m(t,`color`,n.t=i),a!==n.a&&m(t,`cursor`,n.a=a),o!==n.o&&m(t,`opacity`,n.o=o),n},{e:void 0,t:void 0,a:void 0,o:void 0}),t})()})),o(t=>{var n=y()?`rgba(20,26,40,0.98)`:`#fff`,r=`1px solid ${y()?`rgba(255,255,255,0.1)`:`rgba(0,0,0,0.08)`}`;return n!==t.e&&m(e,`background`,t.e=n),r!==t.t&&m(e,`border`,t.t=r),t},{e:void 0,t:void 0}),e}}),null),o(e=>m(t,`background`,D())),e})()};e([`click`]);export{I as t};