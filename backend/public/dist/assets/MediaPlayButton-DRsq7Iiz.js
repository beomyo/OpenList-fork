import{An as e,Ci as t,Ea as n,Fa as r,On as i,Pa as a,Ta as o,Xi as s,aa as c,bt as l,ea as u,ga as d,ka as f,la as p,na as m,pa as h,ta as g,ua as _,xa as v}from"./store-DVTKjpm5.js";import{S as y,V as b,_ as x,h as S,m as C,p as w}from"./tb-Bv34kHrt.js";import{J as T,U as E}from"./media_api-nvc2JWIf.js";import{a as D,n as O,r as k}from"./OpenWithPlayer-BrGyHanv.js";var A=p(`<div style="position:absolute;top:calc(100% + 6px);left:0;z-index:1200;min-width:200px;max-height:340px;overflow-y:auto;padding:5px;border-radius:10px;box-shadow:0 12px 32px rgba(0,0,0,0.35)">`),j=p(`<div style=position:relative;display:inline-flex><style>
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
      </style><div style=display:inline-flex;align-items:stretch;border-radius:8px;overflow:hidden;box-shadow:none><button class="media-split-btn media-split-btn--main"></button><button class="media-split-btn media-split-btn--caret"aria-label=选择播放器 title=选择播放器>`),M=p(`<span style=font-size:10px;opacity:0.8>（不支持）`),N=p(`<button style="width:100%;display:flex;align-items:center;gap:8px;padding:8px 10px;border:none;border-radius:7px;font-size:13px;text-align:left"><span style=flex:1>`),P=`media-play-target`,F=e=>{switch(e){case`browser`:return C;case`vlc`:return w;case`emby`:return y;default:return b}},I=u=>{let{colorMode:p}=t(),y=o(()=>p()===`dark`),b=()=>O(l()),C=(()=>{try{return localStorage.getItem(P)??`browser`}catch{return`browser`}})(),w=()=>[{id:`browser`,name:`浏览器播放`,browser:!0,disabled:!!u.browserUnsupported},...b().map(e=>({id:e.id,name:e.name,browser:!1,disabled:!1}))],[I,L]=f((e=>w().some(t=>t.id===e&&!t.disabled))(C)?C:w().find(e=>!e.browser&&!e.disabled)?.id??(u.browserUnsupported?``:`browser`)),[R,z]=f(!1),[B,V]=f(null),[H,U]=f(null),W=null,G,K=()=>b().find(e=>e.id===I()),q=()=>I()?I()===`browser`?u.browserUnsupported?`选择播放器`:`浏览器播放`:`播放器播放`:`选择播放器`,J=async()=>{if(u.path){let e=await E({path:u.path});return e.code!==200||!e.data?(i.error(e.message||`获取直链失败`),null):T(e.data.url)}if(!u.itemId)return i.error(`缺少媒体信息`),null;let e=await E({id:u.itemId,episode:u.episode});return e.code!==200||!e.data?(i.error(e.message||`获取直链失败`),null):T(e.data.url)},Y=async()=>{if(H())return H();try{let t=await(await fetch(`${e}/@emby/System/Info/Public`)).json();if(t?.Id)return U(String(t.Id)),String(t.Id)}catch{}return null},X=()=>{I()===`browser`||W||(W=I()===`emby`?Y().finally(()=>{W=null}):J().then(e=>(e&&V(e),e)).finally(()=>{W=null}))},Z=(e,t,n,r)=>{window.location.href=k(e,{durl:t,name:u.name??`media`,serverId:n,itemId:r})},Q=async()=>{if(I()===`browser`){if(u.browserUnsupported){i.error(u.unsupportedHint||`该文件无法在浏览器内播放，请选择本地播放器`),z(!0);return}u.onBrowserPlay();return}let e=K();if(!e){if(u.browserUnsupported){i.error(u.unsupportedHint||`没有可用的本地播放器，请先下载该文件`),z(!0);return}u.onBrowserPlay();return}if(e.id===`emby`){if(!u.itemId){i.error(`缺少媒体信息`);return}let t=H();if(t){Z(e.scheme,``,t,u.itemId);return}let n=await Y();if(!n){i.error(`无法获取 Emby 服务器 ID`);return}Z(e.scheme,``,n,u.itemId);return}let t=B();if(t){Z(e.scheme,t);return}let n=await J();n&&(V(n),Z(e.scheme,n))},$=e=>{let t=w().find(t=>t.id===e);if(!t||t.disabled)i.error(u.unsupportedHint||`该文件无法在浏览器内播放，请选择本地播放器`);else{L(e),V(null),z(!1);try{localStorage.setItem(P,e)}catch{}}};return r(()=>{let e=e=>{G&&!G.contains(e.target)&&z(!1)};document.addEventListener(`click`,e),a(()=>document.removeEventListener(`click`,e))}),(()=>{var e=j(),t=e.firstChild.nextSibling,r=t.firstChild,i=r.nextSibling,a=G;return typeof a==`function`?_(a,e):G=e,r.addEventListener(`focus`,X),r.addEventListener(`mouseenter`,X),r.$$click=Q,g(r,v(s,{get component(){return F(I())},size:17}),null),g(r,q,null),i.$$click=e=>{e.stopPropagation(),z(!R())},g(i,v(x,{size:15})),g(e,v(d,{get when(){return R()},get children(){var e=A();return g(e,v(h,{get each(){return w()},children:e=>(()=>{var t=N(),r=t.firstChild;return t.$$click=()=>$(e.id),g(t,v(s,{get component(){return F(e.id)},size:15}),r),g(r,()=>e.name),g(t,v(d,{get when(){return e.disabled},get children(){return M()}}),null),g(t,v(d,{get when(){return m(()=>I()===e.id)()&&!e.disabled},get children(){return v(S,{size:14})}}),null),n(n=>{var r=I()===e.id?y()?`rgba(255,255,255,0.08)`:`rgba(0,0,0,0.05)`:`transparent`,i=y()?`#e2e8f0`:`#1e293b`,a=e.disabled?`not-allowed`:`pointer`,o=e.disabled?.45:1;return r!==n.e&&c(t,`background`,n.e=r),i!==n.t&&c(t,`color`,n.t=i),a!==n.a&&c(t,`cursor`,n.a=a),o!==n.o&&c(t,`opacity`,n.o=o),n},{e:void 0,t:void 0,a:void 0,o:void 0}),t})()})),n(t=>{var n=y()?`rgba(20,26,40,0.98)`:`#fff`,r=`1px solid ${y()?`rgba(255,255,255,0.1)`:`rgba(0,0,0,0.08)`}`;return n!==t.e&&c(e,`background`,t.e=n),r!==t.t&&c(e,`border`,t.t=r),t},{e:void 0,t:void 0}),e}}),null),n(e=>c(t,`background`,D())),e})()};u([`click`]);export{I as t};