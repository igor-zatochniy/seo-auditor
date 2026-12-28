"use strict";
// A page has a fixed position in the lattice. Only its elevation and material change.
// Orthographic projection allows all the pages to share the same lit, rounded geometry.
(() => {
  const clamp = (x, a = 0, b = 1) => x < a ? a : x > b ? b : x;
  const lerp = (a, b, t) => a + (b - a) * t;
  const smooth = x => (x = clamp(x), x*x*(3-2*x));
  const seed = i => { const n = Math.sin(i*83.747+3.75)*43758.5453; return n - Math.floor(n); };
  const DIAG = Math.SQRT1_2, SIN = .514, COS = Math.sqrt(1-SIN*SIN);
  const OFF = 0, SKY = 1, BLUE = 2, DEEP = 3, GOLD = 4, RED = 5, LOW = 6, VIOLET = 7;
  const LABEL = ["У черзі", "Без зауважень", "Без зауважень", "Без зауважень", "Середній пріоритет",
    "Високий пріоритет", "Низький пріоритет", "Без зауважень"];
  function canvas(size) {
    const c = document.createElement("canvas");
    c.width = c.height = size;
    return c;
  }

  // Studio light on a filleted cube. Trace once per camera angle, then shade a small
  // palette from the same hit points, normals, reflections and edge thickness.
  const palettes = [
    ["fdfefe","e9eff9","e2ebfa","c2cee2","f8fcff"],
    ["95eaff","32aeff","168de9","0b59d5","69dfff"],
    ["76c6ff","1775ff","1062f2","0e32c6","4ed0ff"],
    ["488fff","204af7","1640e6","16229f","72aaff"],
    ["ffde78","ffb52d","ff9616","ee5905","ffdc4d"],
    ["ff9382","ff574a","ff382f","d70823","ff9278"],
    ["dbd3ff","b5a0ff","9771fb","6145cf","e0c2ff"],
    ["8697ff","4958ff","3a50fb","2715ab","8595ff"]
  ];
  const hex = h => [0,2,4].map(i=>parseInt(h.slice(i,i+2),16));
  const materials = palettes.map(p=>p.map(hex));
  const slate = ["52637d","39465e","2c3a52","192339","7483a1"].map(hex);
  const caches = new Map();
  const EXTENT = 1.65, RADIUS = .122, HALF = .459;
  function bake(angle = 0) {
    if (caches.has(angle)) return caches.get(angle);
    const full = angle === 0 || angle === 1, res = full ? 164 : 60;
    const yaw = (1-angle)*Math.PI/4, el = lerp(Math.asin(SIN), 1.192, angle);
    const sy = Math.sin(yaw), cy = Math.cos(yaw), se = Math.sin(el), ce = Math.cos(el);
    const vx = sy*ce, vy = se, vz = cy*ce;
    const images = [...materials, slate].map(() => {
      const c = canvas(res), ctx = c.getContext("2d"), img = ctx.createImageData(res,res);
      return {c,ctx,img, data:img.data};
    });
    const r = RADIUS, k = HALF-r, aa = EXTENT/res;
    for(let j=0; j<res; j++) for(let i=0; i<res; i++) {
      const u = (i+.5-res/2)*aa, v = (res/2-j-.5)*aa;
      const ox = cy*u-sy*se*v, oy = ce*v, oz = -sy*u-cy*se*v;
      // Intersect the bounding box and then sphere-trace its rounded edges.
      let t = Math.min(vx > .0001 ? (HALF-ox)/vx : 1, (HALF-oy)/vy, (HALF-oz)/vz);
      let x,y,z,nx,ny,nz,l,d;
      for(let it=0; it<14; it++) {
        x=ox+vx*t; y=oy+vy*t; z=oz+vz*t;
        nx=x-clamp(x,-k,k); ny=y-clamp(y,-k,k); nz=z-clamp(z,-k,k);
        l=Math.sqrt(nx*nx+ny*ny+nz*nz); d=l-r;
        if (d<.00012 || d>1 || t<-.86) break;
        t-=d;
      }
      if (d>aa*.22) continue;
      nx/=l; ny/=l; nz/=l;
      const eye = clamp(nx*vx+ny*vy+nz*vz);
      if(eye<.001) continue;
      const rx=2*eye*nx-vx, ry=2*eye*ny-vy, rz=2*eye*nz-vz;
      const top = Math.max(0,ny)**2;
      const depth=clamp((y+HALF)/(2*HALF));
      const corner=1-Math.max(Math.abs(nx),Math.abs(ny),Math.abs(nz));
      const facet=clamp(corner*18), edge=clamp(1-eye);
      const side = clamp(.5 + .5*(nz-nx)*1.25);
      const window1=smooth((ry-.32)*4)*smooth((.2-rx)*4)*(.53+.47*smooth((rz+.42)*5));
      const window2=smooth((rx-.56)*7)*smooth((-.05-ry)*-6)*smooth((.58-ry)*12);
      const strip=Math.exp(-((rx*.52+ry*.82-rz*.23-.16)**2)*480)*smooth((ry+.48)*6);
      const sheen=clamp(window1*.82+window2*.75+strip*.63);
      const fresnel=.08+.92*edge**3;
      const highlight=clamp(.014 + facet*(sheen*.78+.06)+fresnel*.4+(.25+.6*sheen)*edge**5);
      const cornerGlint=Math.exp(-((x+.29)**2+(z-.37)**2+(y-.446)**2)*109);
      const rim=Math.abs(ny)>.99 ? Math.max(Math.abs(x),Math.abs(z)) : Math.max(Math.abs(y),Math.abs(nx)>.99?Math.abs(z):Math.abs(x));
      const inset=Math.exp(-(((rim-k+.012)/.016)**2));
      const ribbon=clamp(.15-.77*u+.84*v), shine=(.32+.68*ribbon)*inset;
      const bevel = clamp(1.05 - Math.abs(nx)*Math.abs(nz)*.85);
      const transmission = clamp((.28-depth)*2.9 + .55*facet*(1-top)*(.5+.5*side));
      const sh = .78+.22*depth - .14*Math.exp(-((depth-.22)**2)*17) + .06*side;
      const a=(j*res+i)*4, alpha=255*clamp(.5+eye*3-d/aa);
      for(let m=0; m<images.length; m++) {
        const data=images[m].data, c=materials[m]||slate;
        const glass=m!==0 && m!==8;
        const light=clamp((highlight + shine*(.07+.07*top)+cornerGlint*.28)* (glass?1:.52));
        for(let h=0;h<3;h++){
          const above=lerp(c[1][h],c[0][h],clamp(ribbon + .14*Math.cos(7*u+4*v)));
          const face=lerp(c[3][h],c[2][h],clamp(side*.78+.3*depth-.06));
          const below=lerp(face*(glass?sh:1-.09*(1-depth)),c[4][h],transmission*(glass ? .79:.26));
          const value=lerp(below,above,top) * lerp(1,bevel,glass ? .12:.045);
          data[a+h]=lerp(value,255,light);
        }
        data[a+3]=alpha;
      }
    }
    const atlas = images.map(({c,ctx,img})=>{ctx.putImageData(img,0,0);return c;});
    caches.set(angle,atlas);
    return atlas;
  }
  const elevation = tone => tone===RED ? .62 : tone===GOLD ? .34 : tone===LOW ? .24 : tone===OFF ? -.23 : 0;
  function colour(tone,x,y,i) {
    if (tone===0 || tone===1) return RED;
    if (tone===2) return GOLD;
    if (tone===3) return LOW;
    if (tone==null) return OFF;
    const value=x*.42+y*.58+(seed(i+613)-.5)*.33;
    return value<.29?SKY:value<.54?BLUE:value<.78?DEEP:VIOLET;
  }

  // Trim the outermost corners, then visit the rows with a little stagger.
  function grid(n) {
    const cols=Math.ceil(Math.sqrt(n)), rows=Math.ceil(n/cols);
    const points=[];
    for(let j=0;j<rows;j++) for(let i=0;i<cols;i++) {
      const x=i-(cols-1)/2, z=j-(rows-1)/2;
      points.push({x,z,i,j,d:x+z,dist:x*x+z*z,noise:seed(j*cols+i+28)});
    }
    points.sort((a,b)=>a.dist-b.dist || a.x-b.x);
    if(n===98) {
      const extra=points.filter(p=>p.dist===40.5 && p.d===0);
      points.splice(points.indexOf(extra[0]),1); points.splice(points.indexOf(extra[1]),1);
    }
    points.length=n;
    points.sort((a,b)=>(a.d+a.noise*3)-(b.d+b.noise*3));
    points.forEach((p,index)=>{p.index=index;p.ax=(p.i+.5)/cols;p.az=(p.j+.5)/rows;});
    points.sort((a,b)=>a.d-b.d || a.x-b.x);
    return {points,cols,rows};
  }
  // Rounded glyphs in a 1000-unit cap height. The very same mask drives the
  // landing positions, polished face, edge lighting and the extrusion.
  const drawn = {
    7: "M54 0 H654 Q718 0 718 64 V146 C718 180 713 202 694 237 L330 956 Q308 1000 257 1000 H108 Q40 1000 70 938 L440 231 Q451 210 428 210 H54 Q0 210 0 156 V54 Q0 0 54 0Z",
    5: "M138 0 H626 Q680 0 680 54 V146 Q680 200 626 200 H291 Q274 200 272 219 L260 346 C301 322 344 310 402 310 C592 310 726 438 726 638 C726 866 569 1000 343 1000 C193 1000 73 952 10 851 Q-14 811 26 780 L119 712 Q150 691 181 721 C226 772 272 798 344 798 C438 798 492 738 492 650 C492 557 436 501 346 501 C295 501 256 521 225 550 Q204 573 168 562 L69 530 Q30 517 34 469 L79 54 Q84 0 138 0Z"
  };
  function glyphs(score,height) {
    const chars=[...String(score)], gap=.103, widths=chars.map(s=>s==="1" ? .585:.726);
    const ratio=widths.reduce((a,b)=>a+b)+gap*(chars.length-1), pad=5;
    const mask=canvas(1);
    mask.width=Math.ceil(height*ratio)+pad*2;mask.height=height+pad*2;
    const g=mask.getContext("2d",{willReadFrequently:true});
    let x=pad;
    for(let i=0;i<chars.length;i++) {
      const s=chars[i], w=widths[i]*height;
      g.save();g.translate(x,pad);
      if(drawn[s]){
        g.scale(height/1000,height/1000);
        g.fill(new Path2D(drawn[s]));
      }else{
        g.font='600 480px "IBM Plex Sans", "Segoe UI", sans-serif';
        g.lineJoin="round";g.lineWidth=16;
        const m=g.measureText(s);
        g.scale(w/(m.actualBoundingBoxRight+m.actualBoundingBoxLeft+16),height/(m.actualBoundingBoxAscent+m.actualBoundingBoxDescent+16));
        const left=m.actualBoundingBoxLeft+8,top=m.actualBoundingBoxAscent+8;
        g.strokeText(s,left,top);g.fillText(s,left,top);
      }
      g.restore();
      x+=w+gap*height;
    }
    return mask;
  }

  // Euclidean distance transform in two one-dimensional passes. Smooth the
  // normals over a few pixels so even the diagonal stroke catches a clean rim.
  function bevelField(a,w,h) {
    const d=new Float32Array(w*h), t=new Float32Array(w*h), n=Math.max(w,h);
    const v=new Int32Array(n), b=new Float32Array(n+1);
    for(let i=0;i<d.length;i++) d[i]=a[i*4+3]===255?1e8:(a[i*4+3]/255)**2;
    function transform(src,dst,start,stride,len) {
      let k=0;v[0]=0;b[0]=-Infinity;b[1]=Infinity;
      for(let q=1;q<len;q++) {
        let r,p;
        do {
          p=v[k]; r=((src[start+q*stride]+q*q)-(src[start+p*stride]+p*p))/(2*(q-p));
          if(r>b[k])break;
          k--;
        }while(k>=0);
        k++;v[k]=q;b[k]=r;b[k+1]=Infinity;
      }
      k=0;
      for(let q=0;q<len;q++) {
        while(b[k+1]<q)k++;
        const j=v[k];dst[start+stride*q]=(q-j)*(q-j)+src[start+stride*j];
      }
    }
    for(let y=0;y<h;y++)transform(d,t,y*w,1,w);
    for(let x=0;x<w;x++)transform(t,d,x,w,h);
    for(let i=0;i<d.length;i++)d[i]=Math.sqrt(d[i]);
    for(let pass=0;pass<6;pass++) {
      for(let i=2;i<d.length-2;i++)t[i]=(d[i-2]+d[i-1]+d[i]+d[i+1]+d[i+2])*.2;
      for(let i=2*w;i<d.length-2*w;i++)d[i]=(t[i-2*w]+t[i-w]+t[i]+t[i+w]+t[i+2*w])*.2;
    }
    return d;
  }
  const scoreCache=new Map();
  function crystal(score) {
    if(scoreCache.has(score))return scoreCache.get(score);
    const h0=480, mask=glyphs(score,h0),w=mask.width,h=mask.height;
    const g=mask.getContext("2d"), img=g.getImageData(0,0,w,h), a=img.data;
    const d=bevelField(a,w,h);
    const face=canvas(1), wall=canvas(1);
    face.width=wall.width=w;face.height=wall.height=h;
    const fg=face.getContext("2d"),wg=wall.getContext("2d"),side=wg.createImageData(w,h),back=side.data;
    const bell=x=>Math.exp(-x*x);
    const ramp=[[69,232,255],[8,172,255],[0,97,249],[36,53,227],[87,46,240],[152,88,255]];
    for(let y=3;y<h-3;y++)for(let x=3;x<w-3;x++){
      const i=y*w+x,j=i*4;
      if(a[j+3]===0) continue;
      const u=x/w, v=y/h, z=d[i]/h0;
      const dx=(d[i-2]-d[i+2])*.25,dy=(d[i-2*w]-d[i+2*w])*.25;
      const radius=.044, q=clamp(1-z/radius), rim=q**1.45;
      const tilt=.074*Math.exp(-z*20)+.92*rim;
      const nx=dx*tilt,ny=dy*tilt,nz=Math.sqrt(Math.max(0,1-nx*nx-ny*ny));
      const rx=2*nx*nz,ry=2*ny*nz;
      // The wide softbox is reflected in the crown. A second narrower strip
      // runs around the polished edge, with a cooler band due to transmission.
      const up=clamp(.53-dy*.45-dx*.25), sideLight=clamp(.45+dx*.47+dy*.23);
      const key=bell((ry+.60+rx*.28)*4.3);
      const line=bell((ry+.72+rx*.28)*30);
      const right=bell((rx-.73+ry*.4)*8);
      const bounce=bell((ry-.64+rx*.14)*5);
      const graze=bell((z-.012)*186), inner=bell((z-.045)*66);
      const t=clamp(.04+u*.49+v*.52+ny*.1+nx*.12+.074*Math.sin(u*6+v*5.4-1.45),0,.9999)*5;
      const m=Math.floor(t),f=t-m;
      const band=v+.65*u+.15*nx+.33*ny-.052*Math.cos(u*6.2);
      const sweep=bell((band-.43)*5)*.07+.19*smooth((.50-band)*180)*bell((band-.50)*7);
      const reflection=bell((band-.93)*9)*.096+bell((band-1.21)*13)*.16+.1*bell((band-.27)*9);
      const clarity=bell((z-.033)*62)*(.11+.23*sideLight);
      const beam=clamp(.01+sweep+reflection+key*.44+line*.45+right*.46+bounce*.37+graze*.09+inner*up*.06);
      const white=clamp(beam+bell((z-.006)*280)*.62);
      const shade=1-.47*rim-.27*bell((z-.02)*129)*sideLight-.14*(1-up)*inner-.09*bell((v-.33)*5.5);
      const caustic=clamp(clarity+.2*bounce+bell((z-.059)*42)*(.42*sideLight+.04)+.27*rim*sideLight+.16*bell((band-.51)*9));
      const stripe=bell((Math.sin(8*u+5*v+dx*.64)+.43)*3.6);
      for(let c=0;c<3;c++){
        const main=lerp(ramp[m][c],ramp[m+1][c],f);
        const lit=lerp(main*shade,[27,236,255][c],caustic);
        a[j+c]=lerp(lit,255,white);
        back[j+c]=lerp(main*(.42+.20*up),[116,190,255][c],.065+.54*stripe);
      }
      back[j+3]=a[j+3];
    }
    fg.putImageData(img,0,0);wg.putImageData(side,0,0);
    const shape=canvas(1),offsetX=7,offsetY=15;
    shape.width=w+offsetX;shape.height=h+offsetY;
    const layer=shape.getContext("2d");
    for(let i=offsetY;i>0;i-=1) {
      layer.drawImage(wall,Math.round(i*offsetX/offsetY),i);
      if(i===offsetY-3){
        layer.globalCompositeOperation="source-atop";layer.fillStyle="#55dbff96";layer.fillRect(0,0,shape.width,shape.height);
        layer.globalCompositeOperation="source-over";
      }
    }
    layer.drawImage(face,0,0);
    const art={shape,face,w,h,d};
    if(scoreCache.size>=3)scoreCache.delete(scoreCache.keys().next().value);
    scoreCache.set(score,art);
    return art;
  }
  function type(score,n) {
    const art=crystal(score),{w,h,d}=art, rows=n>180?26:13,cols=Math.round(rows*w/h);
    const points=[];
    for(let row=0;row<rows;row++)for(let col=0;col<cols;col++) {
      const x=(col+.5)/cols, y=(row+.5)/rows;
      if(d[Math.floor(y*h)*w+Math.floor(x*w)]<1.6)continue;
      points.push({x,y,tone:colour(9,x,y,col+row*cols),phase:x*.69+y*.31});
    }
    return {art,points,cols,rows};
  }
  function shadow() {
    const c=canvas(128),g=c.getContext("2d"),fill=g.createRadialGradient(64,64,0,64,64,64);
    fill.addColorStop(0,"#0c246e8f"); fill.addColorStop(.38,"#0a286152");
    fill.addColorStop(.75,"#15326810"); fill.addColorStop(1,"#17326400");
    g.fillStyle=fill; g.fillRect(0,0,128,128);return c;
  }

  // ambient: links fly all over a finished map, there is no scan to follow.
  function mount(host, options={}) {
    const cv=document.createElement("canvas"), ctx=cv.getContext("2d");
    if(!ctx) return null;
    const tip=document.createElement("div");
    tip.className="cube-tip"; tip.hidden=true; tip.setAttribute("aria-hidden","true");
    cv.setAttribute("aria-hidden","true");
    host.classList.add("cube-field");
    host.replaceChildren(cv,tip);
    const stamp=shadow(), baseAtlas=bake(0), reduce=matchMedia("(prefers-reduced-motion: reduce)");
    const theme=matchMedia("(prefers-color-scheme: dark)");
    let normal=baseAtlas,stampSize=0;
    const shades=new Map();
    let count=0, layout, W=0,H=0,ratio=1,unit=1, over=null, pointer=null;
    let frame=0,previous=0, clock=0, lastInput=0, active=true, paused=false, dead=false, dark=false;
    let wave=null, selected=null, step=0, share=0, finale=0, goal=null, stage=null, score=null;
    let filter=null, prevTone=null, keyboard=-1, openAt=-10;
    const listen=new AbortController(), on=(el,event,fn)=>el.addEventListener(event,fn,{signal:listen.signal});
    function request() {
      if(!frame && !dead && active && !document.hidden) frame=requestAnimationFrame(tick);
    }
    function measure() {
      W=host.clientWidth; H=host.clientHeight;
      ratio=Math.min(2.25,Math.max(1.35,window.devicePixelRatio||1));
      cv.width=Math.round(W*ratio);cv.height=Math.round(H*ratio);
      ctx.setTransform(ratio,0,0,ratio,0,0);ctx.imageSmoothingEnabled=true;ctx.imageSmoothingQuality="low";
      request();
    }
    const changeTheme=()=>{
      const val=document.documentElement.dataset.theme;
      dark=val?val==="dark":theme.matches;
      request();
    };
    const resize=new ResizeObserver(measure);resize.observe(host);
    const watch=new MutationObserver(changeTheme);
    watch.observe(document.documentElement,{attributes:true,attributeFilter:["data-theme"]});
    const visible=new IntersectionObserver(records=>{active=records[0].isIntersecting;previous=0;request();});
    visible.observe(host);
    on(theme,"change",changeTheme);
    on(reduce,"change",()=>{if(reduce.matches&&goal)finale=1;request();});
    on(document,"visibilitychange",()=>{previous=0;request();});
    changeTheme();measure();

    // Pairs are stable page indices in the current layout. The aggregate resource
    // counter drives the scanner, never the existence or status of an edge.
    let routes=[], beams=[], linksTime=0, nextBeam=0, serial=0, focusPage=null;
    let clockRate=1, lastProgress=0, scanShare=0;
    function setLinks(pairs) {
      const byIndex=[];
      if(layout)for(const p of layout.points)byIndex[p.index]=p;
      const seen=new Set();
      routes=[];beams=[];serial=0;nextBeam=linksTime;focusPage=null;
      for(const [from,to] of pairs) {
        const a=byIndex[from], b=byIndex[to], key=from*601+to;
        if(!a || !b || a===b || seen.has(key))continue;
        seen.add(key);
        const dx=(b.x-a.x)-(b.z-a.z), dz=b.d-a.d;
        routes.push({a,b,dx,dz,id:key});
      }
      request();
    }
    // Spread flights over the board and prefer links near the moving scan front.
    function launch(at,limit) {
      let best,rank=-Infinity;
      for(const r of routes) {
        if(r.a.tone===OFF||r.b.tone===OFF||beams.some(q=>q.r===r))continue;
        const span=Math.abs(r.dx)/(layout.cols+layout.rows);
        let score=1.5*seed(r.id+serial*1553)-(options.ambient?0:Math.abs(r.a.d/(layout.cols+layout.rows)+.5-share)*4)
          -Math.abs(span-.32)*4-(span<.105?3:0);
        for(const q of beams) {
          const other=q.r;
          if(other.a===r.a||other.b===r.a||other.a===r.b||other.b===r.b)score-=3;
          if(other.a===r.b&&other.b===r.a)score-=12;
          const diff=Math.abs(other.a.x-other.a.z+other.b.x-other.b.z-r.a.x+r.a.z-r.b.x+r.b.z);
          score-=Math.max(0,1-diff/(layout.cols*.8))*2.4;
        }
        if(score>rank){best=r;rank=score;}
      }
      if(!best || beams.length>=limit)return;
      serial++;
      beams.push({r:best,start:at,duration:1.18+.34*seed(serial+83),landed:false});
    }
    function prepareLinks(dt,focus,calm) {
      if(!routes.length||step!==1||goal||filter||share>=1) {
        beams=[];focusPage=null;nextBeam=linksTime;return;
      }
      if(!paused&&!calm)linksTime+=dt*clockRate;
      const limit=W<480?2:count>180?4:3;
      if(focusPage!==focus) {
        focusPage=focus;beams=[];nextBeam=linksTime;
        if(focus) {
          const incident=routes.filter(r=>r.a===focus||r.b===focus);
          incident.sort((a,b)=>(a.a!==focus)-(b.a!==focus)||Math.abs(b.dx)-Math.abs(a.dx));
          for(const r of incident.slice(0,limit))beams.push({r,start:linksTime-beams.length*.41,duration:1.65,inspect:true});
        }
      }
      if(!focus) {
        if(!paused&&!calm && !options.ambient && clock-lastProgress>3) {
          beams=beams.filter(q=>linksTime-q.start<q.duration+.34);
        } else if(!beams.length&&nextBeam<=linksTime) {
          for(let j=0;j<limit;j++)launch(linksTime-(j+.45)*1.54/limit,limit);
          nextBeam=linksTime+.37;
        } else if(!paused&&!calm) {
          beams=beams.filter(q=>linksTime-q.start<q.duration+.34);
          if(linksTime>=nextBeam&&beams.length<limit) {
            launch(linksTime,limit);
            nextBeam=linksTime+1.62/limit;
          }
        }
      }
      for(const q of beams) {
        const age=linksTime-q.start;
        q.t=q.inspect?(age/q.duration+.32)%1:age/q.duration;
        q.alpha=q.inspect?1:smooth(age/.13)*(1-smooth((age-q.duration)/.34));
        if(!q.landed&&q.t>=1&&!q.inspect&&!calm&&!paused) {
          q.landed=true;
          q.r.b.v+=4.6;
          q.r.b.strike=linksTime;
        }
      }
    }
    function drawLinks(u,calm) {
      if(!beams.length)return;
      const s=clamp(u/46,.71,1.14), ink=dark?"#077ab8":"#1253d8";
      ctx.save();ctx.lineCap="round";ctx.lineJoin="round";
      for(const q of beams) {
        const {a,b,dx}=q.r, t=clamp(q.t), opacity=q.alpha;
        if(opacity<.01)continue;
        const ax=a.sx,ay=a.sy-u*COS*HALF,bx=b.sx,by=b.sy-u*COS*HALF;
        const span=Math.hypot(bx-ax,by-ay);
        // Keep the apex inside the canvas even when both endpoints are at the back edge.
        const bend=clamp(1-Math.abs(dx)/3)*(ax>W/2?-1:1)*Math.min(span*.34,1.7*u);
        const height=Math.min(H*.226,span*.29+u*.91,Math.max(3,(ay+by)*.5-15*s),Math.min(ay,by)*.79+Math.abs(ay-by)*.24);
        const xAt=v=>lerp(ax,bx,v)+bend*4*v*(1-v);
        const yAt=v=>lerp(ay,by,v)-height*4*v*(1-v);
        const path=(lo,hi)=>{
          const x0=xAt(lo),y0=yAt(lo),x1=xAt(hi),y1=yAt(hi),m=(lo+hi)*.5;
          ctx.beginPath();ctx.moveTo(x0,y0);
          ctx.quadraticCurveTo(2*xAt(m)-(x0+x1)*.5,2*yAt(m)-(y0+y1)*.5,x1,y1);
        };
        const stroke=(color,width,alpha)=>{
          ctx.strokeStyle=color;ctx.lineWidth=width*s;ctx.globalAlpha=alpha*opacity;ctx.stroke();
        };
        const node=(x,y,r,alpha)=>{
          ctx.beginPath();ctx.ellipse(x,y,r,r*.65,0,0,Math.PI*2);
          stroke(ink,3.6,alpha*.72);stroke("#e8fcff",1.55,alpha);
        };
        path(0,1);
        stroke(ink,4.2,.62);stroke("#c3f5ff",1.85,q.inspect ? .96:.9);
        node(ax,ay,5.3*s,1);
        node(bx,by,4.8*s,.55+.45*t);
        if(calm)continue;
        // The luminous tip has a short tapered wake. No full-canvas blur pass.
        const start=Math.max(0,t-.39);
        for(let j=0;j<9;j++) {
          path(lerp(start,t,j/9),lerp(start,t,(j+1)/9));
          stroke("#00dfff",2.8+j*.47,.08+.033*j);
          stroke("#ffffff",1.3+j*.22,.24+.087*j);
        }
        const x=xAt(t),y=yAt(t),r=4.8*s;
        const halo=ctx.createRadialGradient(x,y,0,x,y,r*3.4);
        halo.addColorStop(0,"#faffff");halo.addColorStop(.27,"#5af6ffda");halo.addColorStop(1,"#02caff00");
        ctx.globalAlpha=opacity;ctx.fillStyle=halo;ctx.fillRect(x-r*3.4,y-r*3.4,r*6.8,r*6.8);
        ctx.beginPath();ctx.arc(x,y,r,0,Math.PI*2);ctx.fillStyle="#fff";ctx.fill();stroke("#73f5ff",1.4,1);
        if(q.t>1)node(bx,by,(6+40*(q.t-1))*s,.95);
      }
      ctx.restore();
    }

    function update({tiles=[], total=tiles.length, phase=0, progress=0, labels=null, instant=false}) {
      const next=clamp(Math.round(total),0,600);
      const fresh=next!==count;
      if(instant||fresh)openAt=phase===0&&progress===0?clock:-10;
      if(!next) {
        count=0;routes=[];beams=[];layout=goal=null;ctx.clearRect(0,0,W,H);tip.hidden=true;return;
      }
      if(fresh) {
        count=next; layout=grid(count);routes=[];beams=[]; selected=over=null;keyboard=-1;
        layout.points.forEach(p=>{p.lift=p.v=0;p.born=-10;p.tone=OFF;});
      }
      if(goal) {host.classList.remove("cube-hit");goal=null;finale=0; selected=null; keyboard=-1;}
      if(step!==phase||share!==progress||instant)lastProgress=clock;
      if(step!==phase||instant||fresh) {
        scanShare=clamp(progress);beams=[];focusPage=null;nextBeam=linksTime;serial=0;
        for(const p of layout.points)p.strike=-100;
      }
      step=phase; share=clamp(progress);
      const skip=instant||reduce.matches||paused;
      for(const p of layout.points) {
        const t=tiles[p.index], mat=colour(t,p.ax,p.az,p.index);
        if(p.tone!==mat) {
          p.born=skip||fresh?-10:clock+seed(p.index+54)*.12;
          p.before=p.tone;p.tone=mat;
        }
        p.label=labels?.[p.index] || ("№ "+(p.index+1)+" · "+(t===0?"Критичний пріоритет":LABEL[mat]));
      }
      lastInput=clock;
      request();
    }
    function finish(value, instant=false) {
      if(!Number.isFinite(value)||!count)return;
      score=clamp(Math.round(value),0,100);
      goal=type(score,count);stage=bake(1);
      const still=instant||reduce.matches;
      finale=still?1:0;
      goal.age=still?3.9:0;
      goal.sheet=canvas(1);
      goal.sheet.width=goal.art.shape.width;
      goal.sheet.height=goal.art.shape.height;
      goal.g=goal.sheet.getContext("2d");
      const {w,h,d}=goal.art;
      goal.stars=[[.05,.04],[.34,.21],[.21,.93],[.58,.12],[.89,.56],[.72,.87]].map(([x,y])=>{
        let best=Infinity,k=0;
        for(let i=0;i<d.length;i+=3)if(d[i]>=4&&d[i]<6) {
          const gap=(i%w/w-x)**2+(Math.floor(i/w)/h-y)**2;
          if(gap<best){best=gap;k=i;}
        }
        return {x:(k%w)/goal.sheet.width,y:Math.floor(k/w)/goal.sheet.height};
      });
      wave=over=selected=null;keyboard=-1;tip.hidden=true;
      host.classList.add("cube-hit");
      // Match nearby columns and then rows so the trajectories don't cross
      // unnecessarily. The final mesh can have a different density from the site.
      const source=[...layout.points].sort((a,b)=>(a.x-a.z)-(b.x-b.z)||a.d-b.d);
      const targets=[...goal.points].sort((a,b)=>a.x-b.x||a.y-b.y);
      const n=Math.max(source.length,targets.length);
      const columns=Math.max(3,Math.round(Math.sqrt(n)*.87)), stride=Math.ceil(n/columns);
      const ordered=[], slots=[];
      for(let i=0;i<n;i++) {
        const si=Math.floor(i*source.length/n), ti=Math.floor(i*targets.length/n);
        ordered.push({from:source[si],extra:i>0&&si===Math.floor((i-1)*source.length/n)});
        slots.push({to:targets[ti],merge:i>0&&ti===Math.floor((i-1)*targets.length/n)});
      }
      goal.flights=[];
      for(let j=0;j<n;j+=stride){
        const pages=ordered.slice(j,j+stride).sort((a,b)=>a.from.d-b.from.d);
        const bits=slots.slice(j,j+stride).sort((a,b)=>a.to.y-b.to.y);
        for(let k=0;k<pages.length;k++){
          const {from,extra}=pages[k],{to,merge}=bits[k],idx=j+k;
          const r=seed(idx+612);
          goal.flights.push({from,to,extra,merge,delay:.09+.69*to.phase+.075*seed(idx+321),
            duration:.81+r*.16,lift:.098+.14*seed(idx+513),bend:(seed(idx+832)-.5)*.15,
            spin:(r-.5)*1.53,depth:r});
        }
      }
      request();
    }
    function dot(x,y,w,h,alpha,g=ctx) {
      g.globalAlpha=alpha;
      g.drawImage(stamp,x-w*.5,y-h*.5,w,h);
    }
    // Only the contact shadows need per-frame updates. The large soft shadows
    // depend on the layout, viewport and theme, never on individual elevations.
    const floor=canvas(1);
    let surfaceKey=null;
    function shadows(points,u,digits,opacity=1) {
      const key=[W,H,dark,digits?score:"map",count].join("/");
      if(key!==surfaceKey) {
        surfaceKey=key;
        floor.width=W;floor.height=H;
        const g=floor.getContext("2d");
        for(const p of points) {
          if(digits) dot(p.sx+.07*u,p.sy+.44*u,2*u,1.8*u,dark ? .5:.31,g);
          else {
            dot(p.sx+.21*u,p.base+u*.86,u*3.6,u*2,dark ? .22:.105,g);
            dot(p.sx+.1*u,p.base+u*.60,u*1.98,u*1.18,dark ? .55:.35,g);
          }
        }
      }
      ctx.globalAlpha=opacity;
      ctx.drawImage(floor,0,0,W,H);
    }
    // Tint the material instead of making a solid tile transparent.
    function tint(tone,amount) {
      const level=Math.round(amount*12);
      if(level===12)return normal;
      const key=(dark?1000:0)+level*10+tone;
      if(!shades.has(key)) {
        const img=canvas(stampSize), g=img.getContext("2d");
        g.drawImage(normal[dark?8:OFF],0,0);
        g.globalCompositeOperation="source-atop";
        g.globalAlpha=level/12;
        g.drawImage(normal[tone],0,0);
        const variant=normal.slice();
        variant[tone]=img;
        shades.set(key,variant);
      }
      return shades.get(key);
    }
    function drawCube(atlas,tone,x,y,u,opacity=1,flash=0) {
      const image=atlas[dark && tone===OFF?8:tone], size=u*EXTENT;
      ctx.globalAlpha=opacity;
      ctx.drawImage(image,x-size/2,y-size/2,size,size);
      if(tone===OFF)flash*=.18;
      if(flash>.001) {
        ctx.globalCompositeOperation="lighter";
        ctx.globalAlpha=opacity*flash;
        ctx.drawImage(image,x-size/2,y-size/2,size,size);
        ctx.globalCompositeOperation="source-over";
      }
    }
    function mark(p,u,alpha) {
      const red=p.tone===RED, gold=p.tone===GOLD;
      if(!red&&!gold&&p.tone!==LOW)return;
      const x=p.sx, y=p.sy-u*COS*HALF;
      ctx.save();ctx.translate(x,y);ctx.scale(u,u*.74);
      ctx.globalAlpha=alpha*.95;ctx.strokeStyle="#fff";ctx.lineCap="round";ctx.lineWidth=.077;
      ctx.beginPath();
      if(red) {
        ctx.moveTo(-.127,-.127);ctx.lineTo(.127,.127);
        ctx.moveTo(.127,-.127);ctx.lineTo(-.127,.127);
      } else if(gold) {
        ctx.moveTo(0,-.184);ctx.lineTo(0,.02);ctx.moveTo(0,.155);ctx.lineTo(0,.164);
      } else {ctx.moveTo(-.12,0);ctx.lineTo(.12,0);}
      ctx.stroke();ctx.restore();
    }
    function burst(x,y,r,strength) {
      if(strength<.01)return;
      ctx.save();ctx.translate(x,y);
      ctx.globalAlpha=strength;
      const halo=ctx.createRadialGradient(0,0,0,0,0,r);
      halo.addColorStop(0,"#ffffff");halo.addColorStop(.18,"#c6faffbf");
      halo.addColorStop(.49,"#71dfff52");halo.addColorStop(1,"#68aeff00");
      ctx.fillStyle=halo;ctx.fillRect(-r,-r,r*2,r*2);
      ctx.fillStyle="#ffffff";ctx.rotate(-.17);
      ctx.beginPath();ctx.moveTo(0,-r*.84);
      for(let a=0;a<4;a++){
        ctx.quadraticCurveTo(.032*r,-.032*r,.84*r,0);
        ctx.rotate(Math.PI/2);
      }
      ctx.closePath();ctx.fill();
      ctx.restore();
    }

    function celebration(t,X,Y,W0,H0) {
      // Tiny chips of the original glass catch the light, then settle away.
      const colors=[SKY,BLUE,GOLD,VIOLET,RED,BLUE,SKY];
      for(let i=0;i<16;i++){
        const side=i%2===0?-1:1;
        const dt=(t-1.68-(side===1 ? .48:0)-seed(i+820)*.45)/1.22;
        if(dt<0||dt>1)continue;
        const a=Math.sin(dt*Math.PI);
        const x=X+W0*((side===1?1:0)+side*(-.065+(.09+.117*seed(i+61))*Math.sin(dt*2.19)));
        const y=Y+H0*(.31+.63*seed(i+49)-(.2+.36*seed(i+210))*a+.16*dt*dt);
        const size=H0*(.012+.025*seed(i+51))*Math.sqrt(a);
        ctx.save();ctx.translate(x,y);ctx.rotate(i*.91+dt*side*3.2);
        drawCube(baseAtlas,colors[i%colors.length],0,0,size,.87*a,.24*Math.sin(dt*8+i)**8);
        ctx.restore();
      }
    }
    function scoreFrame() {
      const {art,flights,age:t,sheet,g}=goal;
      const calm=reduce.matches;
      const scale=Math.min(W*.796/art.shape.width,H*.742/art.shape.height);
      const w=art.shape.width*scale, h=art.shape.height*scale;
      const X=(W-w)*.5,Y=(H-h)*.475;
      const u=h/goal.rows;
      const rise=smooth((t-1.35)/1.24);
      const weld=(t-1.57)/.98;
      const waveAt=wave?clock-wave.start:9;
      const pointerX=pointer?clamp((pointer.x-X)/w):null;
      ctx.save();
      // One restrained overshoot on lock-in. All motion uses scene time so
      // pausing freezes the light, the particles and the cube springs together.
      const beat=calm?0:.018*Math.sin(clamp((t-2.40)/.61)*Math.PI)**2;
      ctx.translate(W*.5,H*.5);ctx.scale(1+beat,1+beat);ctx.translate(-W*.5,-H*.5);
      if(t<2.94) {
        const cast=smooth(t/.99);
        if(t<1.12){
          shadows(layout.points,unit,false,1-smooth(t/1.12));
          ctx.globalAlpha=1;
        }
        for(const q of flights) {
          const p=q.from,z=q.to, a=clamp((t-q.delay)/q.duration), e=smooth(a);
          const arc=4*a*(1-a), after=Math.max(0,t-q.delay-q.duration);
          const position=z.x*.87+z.y*.13;
          const alpha=1-smooth((weld-position+.025)/.15);
          q.alpha=alpha*(q.merge?1-smooth((a-.61)/.39):1)*(q.extra?smooth(a/.35):1);
          if(q.alpha<.002)continue;
          const sx=X+art.w*scale*z.x,sy=Y+art.h*scale*z.y;
          const bounce=Math.sin(after*25)*Math.exp(-after*10);
          const light=clamp(1-Math.abs(position-weld)/.105);
          const initial=clamp(1-Math.abs(a-.38)/.23);
          q.x=lerp(p.sx,sx,e)+w*q.bend*arc;
          const clearance=Math.max(0,Math.min(p.sy,sy)-unit*.87);
          q.y=lerp(p.sy,sy,e)-arc*Math.min(H*q.lift,clearance)-u*(.21*bounce+.14*light);
          q.z=lerp((p.d+layout.cols)/(layout.rows+layout.cols),z.y,e)+arc*(q.depth+.22);
          q.sz=lerp(unit,u*1.022,e)*(1-.31*arc+.059*bounce+.09*light);
          q.rot=q.spin*arc;
          q.angle=Math.round(e*7)/7;
          q.mat=a<.405?p.tone:z.tone;
          q.flash=initial*.45+light*.72+.28*Math.exp(-(((t-q.delay-q.duration)/.081)**2));
          q.p=p; q.a=a;
          if(cast>.001)dot(q.x,lerp(p.base+unit*.67,sy+u*.45,e),q.sz*(2.1+arc),q.sz*(1.7+arc),q.alpha*clamp(.32-.18*arc)*cast);
        }
        flights.sort((a,b)=>a.z-b.z);
        for(const q of flights) {
          if(q.alpha<.002)continue;
          if(q.a<.02&&!q.extra) {
            const p=q.p;
            if((p.base-p.sy)/unit>.32)drawCube(normal,p.tone,p.sx,p.base-.19*unit,unit,q.alpha);
          }
          if(q.rot) {
            ctx.save();ctx.translate(q.x,q.y);ctx.rotate(q.rot);
            drawCube(bake(q.angle),q.mat,0,0,q.sz,q.alpha,q.flash);
            ctx.restore();
          }else drawCube(q.angle===0?normal:stage,q.mat,q.x,q.y,q.sz,q.alpha,q.flash);
          if(q.a<.17&&!q.extra)mark({sx:q.x,sy:q.y,tone:q.mat},q.sz,q.alpha*(1-smooth(q.a/.17)));
        }
      }
      if(weld>-.12) {
        const width=sheet.width,height=sheet.height;
        g.globalCompositeOperation="source-over";
        g.clearRect(0,0,width,height);g.drawImage(art.shape,0,0);
        const slope=.13/.87*width/height;
        const sweep=(at,spread,alpha)=>{
          const mid=at*(width+slope*height), r=width*spread;
          const beam=g.createLinearGradient(mid-r,0,mid-r+2*r/(1+slope*slope),2*r*slope/(1+slope*slope));
          beam.addColorStop(0,"#7dcaff00");beam.addColorStop(.27,"#bfe9ff38");
          beam.addColorStop(.45,"#edffff82");beam.addColorStop(.5,"#ffffff");
          beam.addColorStop(.54,"#f8ffffb3");beam.addColorStop(.72,"#8fdcff2e");beam.addColorStop(1,"#59bbff00");
          g.globalCompositeOperation="source-atop";g.globalAlpha=alpha;g.fillStyle=beam;g.fillRect(0,0,width,height);g.globalAlpha=1;
        };
        if(!calm) {
          if(weld<1.25)sweep(weld,.138,.93);
          const pass=(t-2.65)%5.6;
          if(pass>=0&&pass<1.54)sweep(pass*.97-.23,.214,.52);
          if(pointerX!=null&&t>2.7)sweep(pointerX*.87+.13*clamp((pointer.y-Y)/h),.2,.25);
          if(waveAt<1.1){
            const x=(wave.x-X)/scale,y=(wave.y-Y)/scale;
            const pos=waveAt*width*1.4, r=width*.18;
            const pulse=g.createRadialGradient(x,y,Math.max(0,pos-r),x,y,pos+r);
            pulse.addColorStop(0,"#ffffff00");pulse.addColorStop(.5,"#b4ffffac");pulse.addColorStop(1,"#ffffff00");
            g.globalCompositeOperation="source-atop";g.fillStyle=pulse;g.fillRect(0,0,width,height);
          }
        }
        if(weld<1.21) {
          const edge=weld*(width+slope*height), span=.15*width;
          const mat=g.createLinearGradient(edge-span*.85,0,edge-span*.85+span/(1+slope*slope),span*slope/(1+slope*slope));
          mat.addColorStop(0,"white");mat.addColorStop(.5,"#ffffffcb");mat.addColorStop(1,"#fff0");
          g.globalCompositeOperation="destination-in";g.fillStyle=mat;g.fillRect(0,0,width,height);
        }
        dot(X+w*.49,Y+h*1.026,w*1.13,h*.18,(dark ? .56:.19)*rise);
        dot(X+w*.45,Y+h*1.04,w*1.2,h*.27,(dark ? .32:.1)*rise);
        ctx.globalAlpha=1;
        if(!goal.shade||goal.shade.dark!==dark) {
          const c=canvas(1);c.width=width+168;c.height=height+168;
          const s=c.getContext("2d");
          s.filter="blur(25px)";s.drawImage(art.shape,84,84);s.filter="none";
          s.globalCompositeOperation="source-in";s.fillStyle=dark?"#245bff":"#1d37a0";s.fillRect(0,0,c.width,c.height);
          goal.shade={c,dark};
        }
        const shade=goal.shade.c;
        ctx.globalAlpha=(dark ? .39:.21)*smooth((t-2.03)/.78);
        ctx.drawImage(shade,X-84*scale+w*.007,Y-84*scale+h*.048,shade.width*scale,shade.height*scale);
        ctx.globalAlpha=1;
        ctx.drawImage(sheet,X,Y,w,h);
        if(!calm) {
          if(t<4)celebration(t,X,Y,w,h);
          const stars=goal.stars;
          for(let i=0;i<stars.length;i++){
            const star=stars[i];
            const onset=1.57+.98*(star.x*.87+star.y*.13)+.06;
            const flash=Math.exp(-(((t-onset)/.131)**2));
            const again=(t-2.65)%5.6;
            const flare=again>0?Math.exp(-(((again-(.23+star.x*.87+star.y*.13)/.97)/.097)**2)):0;
            const strength=Math.max(flash,flare*.84);
            if(strength>.012)burst(X+w*star.x,Y+h*star.y,h*(.063+.04*seed(i+21))*Math.sqrt(strength),strength);
          }
        }
      }
      ctx.restore();
    }

    function tick(now) {
      frame=0;
      if(dead || !host.isConnected || !active || document.hidden || !W || !H || !layout) return;
      const dt=previous?clamp((now-previous)/1000,0,goal ? .12:.06):.016;
      previous=now;
      const calm=reduce.matches;
      if(!paused)clock+=dt;
      if(wave && clock-wave.start>2.6)wave=null;
      const {points,cols,rows}=layout;
      const n=cols+rows;
      unit=Math.min(W*.93/(DIAG*(n-(count===98?2:0))+.45), H*.88/(n*DIAG*SIN+1.45),W*.3);
      const u=unit, middle=H*.484;
      // Resample the shared atlas only when the grid or viewport changes.
      const size=Math.min(baseAtlas[0].width,Math.ceil(u*ratio*EXTENT));
      if(size!==stampSize) {
        stampSize=size;shades.clear();
        normal=baseAtlas.map(img=>{
          const c=canvas(size), g=c.getContext("2d");
          g.imageSmoothingQuality="high";g.drawImage(img,0,0,size,size);
          return c;
        });
      }
      ctx.clearRect(0,0,W,H);
      if(goal){
        if(calm)goal.age=3.9;
        else if(!paused)goal.age+=dt*clockRate;
        finale=clamp(goal.age/3.88);
      }
      if(!goal||finale<1) {
        if(keyboard>=0 && !goal)over=points[keyboard];
        else if(!pointer||goal)over=null;
        const focused=selected||over;
        const motion=!calm&&!paused;
        if(motion)scanShare=lerp(scanShare,share,1-Math.exp(-dt*7));else scanShare=share;
        prepareLinks(dt,focused,calm);
        const inspect=!!focusPage&&beams.length>0;
        const scan=(scanShare-.5)*n*.91;
        const scanning=step===1&&!goal&&!focused&&!filter&&share<1&&!options.ambient;
        let unsettled=false;
        for(const p of points) {
          const x=W/2+(p.x-p.z)*DIAG*u;
          const base=middle+p.d*DIAG*SIN*u;
          const born=clock-p.born;
          const hit=focused?Math.hypot(p.x-focused.x,p.z-focused.z):99;
          const aim=hit<.1 ? .57:hit<1.1 ? .11:0;
          const d=wave?(clock-wave.start)*(7+cols*.4)-Math.hypot(p.x-wave.gx,p.z-wave.gz):99;
          const ring=Math.exp(-d*d*1.7);
          const phase=p.x*.56+p.z*.36;
          const swell=.105*Math.sin(phase+clock*1.44)+.045*Math.sin(p.z*.83-clock*1.14);
          const delta=(p.x*1.1+p.z*.68-scan)/Math.max(1,n/33);
          const pass=scanning?Math.exp(-delta*delta*.74):0;
          const arrival=step===1?Math.exp(-Math.max(0,linksTime-p.strike)*5.4):0;
          const match=filter!=null&&filter(p.index);
          const related=inspect&&(p===focused||beams.some(q=>q.r.a===p||q.r.b===p));
          const reveal=motion&&born<.64?Math.sin(Math.PI*clamp(born/.56))*Math.exp(-Math.max(0,born)*2.3):0;
          const shown=born<0&&motion?p.before:p.tone;
          const target=aim+(motion?ring*.59:0)+pass*.26+(match ? .26:0)+(related&&p!==focused ? .14:0);
          if(!motion)p.lift=target;
          else {
            const steps=Math.ceil(dt/.012);
            for(let i=0;i<steps;i++) {
              p.v+=((target-p.lift)*294-p.v*23)*dt/steps;
              p.lift+=p.v*dt/steps;
            }
          }
          if(Math.abs(p.lift-target)+Math.abs(p.v)>.005)unsettled=true;
          const enter=calm||clock-openAt>1.4?1:clamp((clock-openAt-.58*(p.d/n+.5)-.06*p.noise)/.67);
          const opening=enter===1?0:.28*Math.sin(enter*Math.PI)**2-.43*(1-smooth(enter));
          const height=elevation(shown)+swell+p.lift+reveal*.92+.035*(p.noise-.5)+opening;
          p.sx=x;p.sy=base-height*u*COS;p.base=base;p.shown=shown;
          p.light=clamp(pass*.32+ring*.23+reveal*.32+arrival*.36+(hit<.1 ? .15:0),0,.58);
          const alpha=filter&&!match ? .14:inspect&&!related ? .27:scanning ? 1-.32*smooth((delta+.3)/2):1;
          p.alpha=motion?lerp(p.alpha??alpha,alpha,1-Math.exp(-dt*14)):alpha;
          if(Math.abs(alpha-p.alpha)>.015)unsettled=true;
        }
        if(!goal) {
          shadows(points,u,false);
          for(const p of points) {
            const alpha=p.alpha, material=tint(p.shown,alpha);
            const gap=(p.base-p.sy)/u;
            if(gap>.135) dot(p.sx+.04*u,p.base+.14*u,u*1.75,u*.98,alpha*clamp(gap*.72,0,.49));
            // Lower courses keep the elevated tiles seated. Their shadows fall on
            // the preceding row in painter order, independently of the tile colour.
            if(gap>.32)drawCube(material,p.shown,p.sx,p.base-.19*u,u);
            if(gap>.13)dot(p.sx+.32*u,p.base-.22*u,u*1.95,u*1.12,alpha*clamp(gap*.94,0,.65));
            drawCube(material,p.shown,p.sx,p.sy,u,1,p.light*alpha);
            if(p.shown===p.tone)mark(p,u,alpha);
          }
          drawLinks(u,calm);
          tooltip(focused);
        }
        if(motion&&(unsettled||clock-lastInput<.85||beams.length)) request();
      }
      if(goal)scoreFrame();
      ctx.globalAlpha=1;
      if(!paused&&!calm && (options.continuous || wave || (goal && finale<1)))request();
    }

    function pick(x,y) {
      if(!layout||goal)return null;
      let top=null, dist=1.05;
      for(let i=layout.points.length-1;i>=0;i--) {
        const p=layout.points[i], dx=Math.abs(x-p.sx)/unit,dy=(y-p.sy)/unit;
        if(dx>.66 || Math.abs(dy)>.72-dx*SIN)continue;
        const d=dx*.87+Math.abs(dy+.33);
        if(d<dist){dist=d;top=p;}
      }
      return top;
    }
    function tooltip(p) {
      if(!p||goal||!p.label){tip.hidden=true;prevTone=null;return;}
      const edge=focusPage===p&&beams[0]?.r;
      const name=q=>q.label.split("\n")[0].split(" · ")[0];
      const text=edge?name(p)+(edge.a===p?" → "+name(edge.b):" ← "+name(edge.a))+"\n"+(p.label.split("\n")[1]||p.label.split(" · ")[1]||""):p.label;
      if(prevTone!==text) {
        tip.textContent=text;
        tip.hidden=false;
        prevTone=text;
      }
      const w=tip.offsetWidth,h=tip.offsetHeight;
      const y=edge&&p.sy+unit*.8+h+9<H?p.sy+unit*.8+6:p.sy-unit*.83-h-5;
      tip.style.transform="translate("+Math.round(clamp(p.sx-w/2,3,W-w-3))+"px,"+Math.round(y<0?p.sy+unit*.78+4:y)+"px)";
    }
    function locate(e){
      const r=cv.getBoundingClientRect();return {x:e.clientX-r.left,y:e.clientY-r.top};
    }
    function press(at) {
      const p=over||pick(at.x,at.y);
      selected=selected===p?null:p;
      if(!paused&&!reduce.matches&&(p||goal))wave={...at,gx:p?.x,gz:p?.z,start:clock};
      if(p||goal)options.pulse?.();
      request();
    }
    on(host,"pointermove",e=>{
      if(e.pointerType==="touch")return;
      keyboard=-1;pointer=locate(e);
      over=pick(pointer.x,pointer.y);
      if(!goal)host.classList.toggle("cube-hit",!!over);
      request();
    });
    on(host,"pointerleave",()=>{pointer=null;over=null;request();});
    on(host,"click",e=>{keyboard=-1;press(locate(e));});
    on(host,"keydown",e=>{
      if(e.key==="Escape"){keyboard=-1;pointer=selected=null;request();return;}
      if(!layout||goal||e.altKey||e.ctrlKey||e.metaKey)return;
      const arrows={ArrowLeft:-1,ArrowRight:1,ArrowUp:-layout.cols,ArrowDown:layout.cols};
      if(Object.hasOwn(arrows,e.key)){
        e.preventDefault();selected=pointer=null;
        keyboard=clamp(keyboard<0?Math.floor(count/2):keyboard+arrows[e.key],0,count-1);
        host.setAttribute("aria-label",layout.points[keyboard].label);
        request();
      }else if((e.key==="Enter"||e.key===" ")&&keyboard>=0) {
        e.preventDefault(); const p=layout.points[keyboard];press({x:p.sx,y:p.sy-.35*unit});
      }
    });
    on(host,"blur",()=>{keyboard=-1;selected=null;request();});
    return {update,finish,setLinks,
      setProgress(value){share=clamp(value);lastProgress=lastInput=clock;request();},
      speed(value){clockRate=clamp(value,.5,2);},
      pause(value){paused=!!value;previous=0;request();},
      clear(){selected=pointer=over=null;keyboard=-1;prevTone=null;tip.hidden=true;request();},
      highlight(value){filter=value;request();},
      ripple(index){
        const p=layout?.points.find(q=>q.index===index);
        if(!p||goal||paused||reduce.matches)return;
        wave={x:p.sx,y:p.sy,gx:p.x,gz:p.z,start:clock};request();
      },
      destroy(){
        dead=true;cancelAnimationFrame(frame);resize.disconnect();watch.disconnect();visible.disconnect();
        listen.abort();host.classList.remove("cube-field","cube-hit");host.replaceChildren();
      }
    };
  }
  window.seoCubes={mount,prepare(value) {
    if(Number.isInteger(value)&&value>=0&&value<=100)crystal(value);
    bake(1);
    for(let i=1;i<7;i++)bake(i/7);
  }};
})();
