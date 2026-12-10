(function(){
  var root=window.__root||'.';
  var q=document.getElementById('q'),res=document.getElementById('results'),idx=null,loading=null,sel=-1;
  var side=document.getElementById('side'),nav=side.querySelector('.side-nav'),menu=document.getElementById('menu');
  // below the breakpoint the sidebar is a drawer; the button, a nav link, a
  // tap on the backdrop and Escape all close it. The root class draws the
  // backdrop (it takes the tap, so nothing underneath is clicked) and locks
  // the page scroll.
  function drawer(open){side.classList.toggle('open',open);document.documentElement.classList.toggle('drawer-open',open);
    menu.setAttribute('aria-expanded',open);if(open)reveal()}
  menu.onclick=function(){drawer(!side.classList.contains('open'))};
  side.addEventListener('click',function(e){if(e.target.closest('a'))drawer(false)});
  document.addEventListener('keydown',function(e){
    var tag=e.target&&e.target.tagName;
    var inField=tag==='INPUT'||tag==='TEXTAREA'||tag==='SELECT'||(e.target&&e.target.isContentEditable);
    if(((e.metaKey||e.ctrlKey)&&e.key.toLowerCase()==='k')||(e.key==='/'&&!inField)){
      e.preventDefault();q.focus();q.select();return;
    }
    if(e.key==='Escape'){if(document.activeElement===q)q.value='';setOpen(false);q.blur();drawer(false)}
  });
  function setOpen(open){res.hidden=!open;q.setAttribute('aria-expanded',open?'true':'false')}
  // one fetch shared by every keystroke that arrives before the index does
  function load(){return loading||(loading=fetch(root+'/search.json').then(function(r){return r.json()}).then(function(j){
    j.forEach(function(p){p.t=p.Title.toLowerCase();p.Parts.forEach(function(s){s.h=(s.Heading||'').toLowerCase();s.b=s.Text.toLowerCase()})});
    idx=j},function(e){loading=null;throw e}))}
  function esc(s){return s.replace(/[&<>"]/g,function(c){return{'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;'}[c]})}
  function escRe(s){return s.replace(/[.*+?^${}()|[\]\\]/g,'\\$&')}
  // highlights on the raw text and escapes each piece, so a term never matches
  // inside an entity or an earlier <em>
  function mark(t,terms){var re=new RegExp('('+terms.map(escRe).join('|')+')','ig');
    return t.split(re).map(function(x,i){return i%2?'<em>'+esc(x)+'</em>':esc(x)}).join('')}
  function snippet(t,terms){var l=t.toLowerCase(),i=-1;for(var k=0;k<terms.length;k++){i=l.indexOf(terms[k]);if(i>=0)break}
    if(i<0)i=0;var s=Math.max(0,i-60);return (s?'…':'')+mark(t.slice(s,s+160),terms)+'…'}
  // occurrences of w in s, stopping at 5 — every score caps a term there
  function count(s,w){var n=0,i=s.indexOf(w);while(i>=0&&n<5){n++;i=s.indexOf(w,i+w.length)}return n}
  function countWord(s,re){if(!s)return 0;re.lastIndex=0;var n=0;while(n<5&&re.test(s))n++;return n}
  // a page ranks on matching all terms, word-boundary title/heading hits, and
  // body matches; the hit links to the section that matches best.
  function search(){var v=q.value.trim().toLowerCase();if(!v){setOpen(false);return}
    load().then(function(){
      var terms=v.split(/\s+/).filter(Boolean);if(!terms.length){setOpen(false);return}
      var wordRes=terms.map(function(w){return new RegExp('(?:^|[^a-z0-9_])'+escRe(w)+'(?:$|[^a-z0-9_])','g')});
      var hits=[];
      idx.forEach(function(p){
        var score=0,best=p.Parts[0],top=0,matched=0;
        var sum=terms.map(function(){return 0}),wsum=terms.map(function(){return 0});
        p.Parts.forEach(function(s){
          var n=0;
          terms.forEach(function(w,k){
            var h=count(s.h,w),b=count(s.b,w),hw=countWord(s.h,wordRes[k]),bw=countWord(s.b,wordRes[k]);
            sum[k]+=h+b;wsum[k]+=hw+bw;
            if(hw)n+=12;else if(h)n+=3;
            n+=b+bw*2;
          });
          if(n>top){top=n;best=s}
        });
        terms.forEach(function(w,k){
          var tw=countWord(p.t,wordRes[k])>0,ts=p.t.indexOf(w)>=0;
          if(tw)score+=30;else if(ts)score+=8;
          score+=Math.min(sum[k],5)+Math.min(wsum[k],5)*2;
          if(ts||sum[k]>0)matched++;
        });
        if(matched>0){
          score+=(matched===terms.length?1000:matched*100);
          hits.push([score,p,best]);
        }
      });
      hits.sort(function(a,b){return b[0]-a[0]});hits=hits.slice(0,12);sel=-1;
      res.innerHTML=hits.map(function(h){var p=h[1],s=h[2];
        return '<a href="'+root+p.URL+(s.ID?'#'+s.ID:'')+'" role="option"><strong>'+esc(p.Title)+'</strong> <small>'+esc(p.Section)+(s.Heading?' › '+esc(s.Heading):'')+'</small><small>'+snippet(s.Text,terms)+'</small></a>'}).join('')||'<a><small>No results</small></a>';
      setOpen(true)})}
  // a picked hit closes the panel and leaves the input, so a same-page
  // anchor jump isn't covered by the results and the bar gets its breadcrumb back
  function done(){setOpen(false);sel=-1;q.blur();if(res.contains(document.activeElement))document.activeElement.blur()}
  res.addEventListener('click',function(e){if(e.target.closest('a[href]'))done()});
  // the whole pill focuses the input; narrow screens show only its icon
  document.getElementById('search').addEventListener('click',function(e){if(!e.target.closest('.results'))q.focus()});
  q.addEventListener('input',search);q.addEventListener('focus',function(){if(q.value)search()});
  q.addEventListener('keydown',function(e){var as=res.querySelectorAll('a[href]');if(!as.length)return;
    if(e.key==='ArrowDown'){sel=Math.min(sel+1,as.length-1)}else if(e.key==='ArrowUp'){sel=Math.max(sel-1,0)}else if(e.key==='Enter'){var target=as[sel>=0?sel:0];if(target){var href=target.href;done();location.href=href}return}else return;
    e.preventDefault();as.forEach(function(a,i){a.classList.toggle('sel',i===sel)});as[sel].scrollIntoView({block:'nearest'})});
  document.addEventListener('click',function(e){if(!e.target.closest('.search'))setOpen(false);
    if(side.classList.contains('open')&&!e.target.closest('#side,#menu'))drawer(false)});
  // heading anchors (preserve inline child elements such as <code>)
  document.querySelectorAll('.doc h2[id],.doc h3[id]').forEach(function(h){var a=document.createElement('a');a.href='#'+h.id;while(h.firstChild)a.appendChild(h.firstChild);h.appendChild(a)});
  // scroll the active sidebar link into the middle of the nav
  function reveal(){var act=nav.querySelector('a.active');if(act)nav.scrollTop=act.offsetTop-nav.offsetTop-nav.clientHeight/2}
  reveal();
})();
(function(){
  var esc=function(s){return s.replace(/&/g,'&amp;').replace(/</g,'&lt;')};
  // Token-first highlighter: protected regions (strings, comments) are matched
  // once and emitted verbatim; keyword/flag rules only ever see the gaps
  // between them, so JSON inside a bash string or a Go struct tag can never
  // pick up keyword colors.
  function hl(t,prot,cls,gap){
    var out='',i=0,m;prot.lastIndex=0;
    while((m=prot.exec(t))){
      out+=gap(esc(t.slice(i,m.index)));
      out+='<span class="'+cls(m[0],prot.lastIndex,t)+'">'+esc(m[0])+'</span>';
      i=prot.lastIndex;
      if(m.index===prot.lastIndex)prot.lastIndex++; // zero-width safety
    }
    return out+gap(esc(t.slice(i)));
  }
  document.querySelectorAll('.doc pre > code').forEach(function(c){
    var m=/language-([\w-]+)/.exec(c.className||'');var lang=m?m[1]:'';c.parentNode.setAttribute('data-lang',lang);
    if(c.parentNode.classList.contains('term'))return;
    if(/^(sh|bash|shell|console|fish|zsh)$/.test(lang)){
      c.innerHTML=c.textContent.split('\n').map(function(l){
        if(/^\s*#/.test(l))return '<span class="c">'+esc(l)+'</span>';
        var o=hl(l,/'[^']*'|"[^"]*"/g,
          function(){return 's'},
          function(g){return g.replace(/(^|\s)(--?[\w][\w-]*)/g,'$1<span class="n">$2</span>')
            .replace(/(\$\{?[A-Za-z_]\w*\}?)/g,'<span class="a">$1</span>')
            .replace(/(\s)(#.*)$/,'$1<span class="c">$2</span>')});
        o=o.replace(/^(\s*)(\$ |&gt; )/,'$1<span class="p">$2</span>');
        o=o.replace(/^(\s*(?:<span class="p">[^<]*<\/span>)?)(any|anyrt|curl|make|go|nix|git|uv|cargo|export|cd|python3|pnpm)\b/,'$1<span class="k">$2</span>');
        return o}).join('\n');
    }else if(/^(json|jsonc|yaml|yml|toml)$/.test(lang)){
      c.innerHTML=hl(c.textContent,/"[^"\n]*"|'[^'\n]*'|#.*$|\/\/.*$/gm,
        function(s,end,t){
          if(s[0]==='#'||s[0]==='/')return 'c';
          return /^\s*:/.test(t.slice(end))?'k':'s'},
        function(g){return g.replace(/\b(true|false|null)\b/g,'<span class="a">$1</span>')
          .replace(/([:\s,\[=])(-?\d+(?:\.\d+)?)(?=[\s,\]}]|$)/g,'$1<span class="a">$2</span>')});
    }else if(/^(py|python)$/.test(lang)){
      c.innerHTML=hl(c.textContent,/"""[\s\S]*?"""|'''[\s\S]*?'''|"[^"\n]*"|'[^'\n]*'|#.*$/gm,
        function(s){return s[0]==='#'?'c':'s'},
        function(g){return g.replace(/\b(def|return|if|elif|else|for|in|while|import|from|as|with|not|and|or|class|try|except|raise|yield|lambda|pass|await|async)\b/g,'<span class="k">$1</span>')
          .replace(/\b(None|True|False)\b/g,'<span class="a">$1</span>')
          .replace(/\b(\d+(?:\.\d+)?)\b/g,'<span class="a">$1</span>')
          .replace(/\b(use|effect|span|print|main)(?=\()/g,'<span class="n">$1</span>')});
    }else if(/^(go|rust|rs|js|javascript|ts|typescript)$/.test(lang)){
      c.innerHTML=hl(c.textContent,/\/\/.*$|`[^`]*`|"[^"\n]*"|'[^'\n]*'/gm,
        function(s){return s[0]==='/'?'c':'s'},
        function(g){return g.replace(/\b(func|let|const|var|return|if|else|for|range|await|async|fn|use|pub|struct|impl|match|import|export|new|type|interface|defer|chan|map|package)\b/g,'<span class="k">$1</span>')
          .replace(/\b(true|false|null|nil|undefined)\b/g,'<span class="a">$1</span>')
          .replace(/\b(\d+(?:\.\d+)?)\b/g,'<span class="a">$1</span>')});
    }
  });
})();
(function(){
  // copy button on every code block. For shell/terminal blocks written as
  // "$ cmd" sessions, copy only the commands (with prompts stripped and
  // multiline continuations, open quotes, or heredocs preserved); every
  // other block copies verbatim.
  if(!navigator.clipboard)return;
  function extractShellCommands(code){
    var pre=code.parentNode,isTerm=pre.classList.contains('term'),raw='';
    if(isTerm){
      for(var i=0;i<code.childNodes.length;i++){
        var n=code.childNodes[i];
        if(n.nodeType===1&&n.classList.contains('out'))continue;
        raw+=n.textContent;
      }
    }else{
      raw=code.textContent;
    }
    var lines=raw.split('\n'),cmds=[],cont=false,quote='',heredoc='';
    function trackState(s){
      if(heredoc){if(s.trim()===heredoc)heredoc='';return}
      for(var j=0;j<s.length;j++){
        var ch=s[j];
        if(quote==="'"){if(ch==="'")quote=''}
        else if(quote==='"'){if(ch==='\\'){j++;continue}if(ch==='"')quote=''}
        else{
          if(ch==='\\'){j++;continue}
          if(ch==="'"||ch==='"'){quote=ch}
          else if(ch==='<'&&s[j+1]==='<'){
            var hm=/^<<-?\s*['"]?([A-Za-z_]\w*)['"]?/.exec(s.slice(j));
            if(hm){heredoc=hm[1];break}
          }
        }
      }
    }
    lines.forEach(function(l){
      var isPrompt=/^\s*\$ /.test(l)&&!quote&&!heredoc;
      if(isPrompt){
        var cmd=l.replace(/^\s*\$ /,'');
        cmds.push(cmd);
        trackState(cmd);
        cont=/\\\s*$/.test(cmd)||!!quote||!!heredoc;
      }else if(cont){
        cmds.push(l);
        trackState(l);
        cont=/\\\s*$/.test(l)||!!quote||!!heredoc;
      }
    });
    return cmds.length?cmds.join('\n'):raw;
  }
  document.querySelectorAll('.doc pre > code').forEach(function(c){
    var pre=c.parentNode,lang=pre.getAttribute('data-lang')||'';
    var isShell=pre.classList.contains('term')||/^(sh|bash|shell|console|fish|zsh)$/.test(lang);
    var b=document.createElement('button');
    b.type='button';b.className='copy';b.textContent='copy';b.setAttribute('aria-label','Copy to clipboard');
    b.onclick=function(){
      var t=isShell?extractShellCommands(c):c.textContent;
      navigator.clipboard.writeText(t.replace(/\n+$/,'')).then(function(){
        b.textContent='copied';b.classList.add('done');
        setTimeout(function(){b.textContent='copy';b.classList.remove('done')},1500)});
    };
    pre.appendChild(b);
  });
})();
