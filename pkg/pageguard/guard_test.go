package pageguard

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// helper is a page's escape function and its function for addresses, as
// a caller gives them to the guard on trust.
const helper = `function esc(s){ return String(s).replace(/[&<>"']/g,c=>"&#"+c.charCodeAt(0)+";"); }
function link(u){ return /^\//.test(u)?esc(u):"#"; }`

var opts = Options{Trusted: []string{helper}, Escape: []string{"esc"}, Address: []string{"link"}}

func check(js string) []Finding { return CheckScript(helper+"\n"+js, opts) }

// Each script here writes HTML from constants, from numbers that the
// script worked out, from escaped values, and from HTML that the script
// built by the same rule. The guard has no finding in them.
func TestTheGuardPassesAValueThatIsEscaped(t *testing.T) {
	for _, js := range []string{
		`el.innerHTML="";`,
		`el.innerHTML="<b>"+esc(d.name)+"</b>";`,
		`el.innerHTML="<td class='"+(d.late?"late":"")+"' title='"+esc(d.why)+"'>"+(100*d.share).toFixed(1)+"%</td>";`,
		`el.innerHTML=d.list.map(x=>"<li>"+esc(x.name)+" "+(x.n-1)+"</li>").join("")||"<li>none</li>";`,
		`el.innerHTML=(d.on&&"<b>on</b>")+("id" in d?"<i>has an id</i>":"")+(d instanceof Array?"<i>a list</i>":"");`,
		`el.innerHTML=d.list.slice(0,9).filter(x=>x.on).map(function(x){ return "<li>"+esc(x)+"</li>"; }).join("<br>");`,
		`const money=c=>(c<0?"-$":"$")+Math.abs(c/100).toLocaleString(); el.innerHTML="<b>"+money(d.cost)+"</b>";`,
		`const mmz=m=>String(Math.floor(m/60)%24).padStart(2,"0")+":"+String(Math.floor(m)%60).padStart(2,"0"); el.innerHTML=mmz(d.pos);`,
		`function row(x){ return "<tr><td>"+esc(x.a)+"</td></tr>"; } el.innerHTML="<table>"+d.rows.map(row).join("")+"</table>";`,
		`function tree(v){ if(Array.isArray(v)) return v.map(tree).join(", "); return esc(v); } el.innerHTML=tree(d);`,
		`let out="<ul>"; for(const x of d.list){ out+="<li>"+esc(x)+"</li>"; } out+="</ul>"; el.innerHTML=out;`,
		`const names={a:"first",b:"second"}; el.innerHTML="<b>"+names[d.kind]+"</b> "+new Date(d.at).toLocaleTimeString();`,
		`el.innerHTML="<a href='/ops/"+esc(d.code)+"'>open</a> <a href='"+link(d.next)+"'>next</a>";`,
		"el.innerHTML=`<b>${esc(d.name)}</b> ${d.n*2}`;",
		`el.insertAdjacentHTML("beforeend","<p>"+esc(d.note)+"</p>");`,
		`a.href="/ops/"+d.code; b.href=URL.createObjectURL(blob); location.href="/ops/"+code; c.href="https://example.org/docs";`,
		`e.setAttribute("viewBox","0 0 "+w+" "+h); e.setAttribute("href","/x/"+d.id);`,
		`function load(){} el.textContent=d.anything; el.title=d.other; setTimeout(load, 100); setInterval(()=>load(), 5000); setTimeout(function(){ load(); }, 1);`,
		`const s=el.innerHTML; if(a<b) el.className=d.kind;`,
	} {
		if f := check(js); len(f) != 0 {
			t.Errorf("the guard fails a safe script:\n  %s%s", js, Describe(f))
		}
	}
}

// Each script here has 1 place where a value of the data can become
// markup or script. The guard finds it, and names the part.
func TestTheGuardFindsAValueThatIsNotEscaped(t *testing.T) {
	for _, tc := range []struct{ js, near string }{
		{`el.innerHTML="<b>"+d.name+"</b>";`, "d.name"},
		{`el.innerHTML=d.html;`, "d.html"},
		{`el.outerHTML="<b>"+esc(d.a)+d.b+"</b>";`, "d.b"},
		{`el.innerHTML+="<i>"+name+"</i>";`, "name"},
		// A field that holds a number is not a number to the guard.
		{`el.innerHTML="<td>"+d.flights+"</td>";`, "d.flights"},
		{`el.innerHTML="<td>"+d.list.length+"</td>";`, "d.list.length"},
		{`el.innerHTML=d.list.map(x=>"<li>"+x.name+"</li>").join("");`, "x.name"},
		{`el.innerHTML=d.list.map(x=>"<li>"+esc(x.name)+"</li>").join(d.sep);`, "d.sep"},
		{`el.innerHTML=d.on?"<b>on</b>":d.text;`, "d.text"},
		{`el.innerHTML=esc(d.a)||d.b;`, "d.b"},
		{`el.innerHTML=d.on&&d.html;`, "d.html"},
		// A property with the name of an operator: d.in is a value.
		{`el.innerHTML="<b>"+esc(d.in)+"</b> "+d.name+(d.kind==="a"?" x":" y");`, "d.name"},
		{`el.innerHTML="in "+d.in+" out";`, "d.in"},
		{`function row(x){ return "<tr><td>"+x.a+"</td></tr>"; } el.innerHTML=d.rows.map(row).join("");`, "x.a"},
		{`const cell=(v)=>"<td>"+v+"</td>"; el.innerHTML=cell(esc(d.a));`, "v"},
		// A name that is a parameter in 1 place and holds a constant in
		// another is not followed.
		{`let v="a"; const cell=(v)=>"<td>"+v+"</td>"; el.innerHTML=cell(d.a);`, "v"},
		{`let out=""; for(const x of d.list){ out+="<li>"+x+"</li>"; } el.innerHTML=out;`, "out"},
		{`const rows=[]; rows.push("<li>"+d.name+"</li>"); el.innerHTML=rows.join("");`, "rows"},
		{`el.innerHTML=JSON.stringify(d);`, "JSON.stringify(d)"},
		{`el.innerHTML=encodeURIComponent(d.q);`, "encodeURIComponent(d.q)"},
		{`el.innerHTML=esc(d.a).replace("&amp;","&");`, "replace"},
		{"el.innerHTML=`<b>${d.name}</b>`;", "d.name"},
		{`el.insertAdjacentHTML("beforeend",d.note);`, "d.note"},
		{`document.write("<p>"+location.hash+"</p>");`, "location.hash"},
		// Script in an attribute, and an address that holds script.
		{`el.innerHTML="<a href='#' onclick='go(\""+esc(d.id)+"\")'>go</a>";`, "onclick"},
		{`el.innerHTML="<img src=x onerror='load()'>";`, "onerror"},
		{`el.innerHTML="<a onclick="+esc(d.x)+">go</a>";`, "a string of the script has an attribute for an event"},
		{`el.innerHTML="<a onclick='go(\""+esc(d.x)+"\")'>go</a>";`, "an attribute for an event has a value in it"},
		{`el.innerHTML="<a href='javascript:void(0)'>x</a>";`, "javascript"},
		{`el.innerHTML="<a href='"+esc(d.url)+"'>x</a>";`, "esc(d.url)"},
		{`el.innerHTML="<img src='"+d.icon+"'>";`, "d.icon"},
		{`el.innerHTML="<b class="+esc(d.kind)+">x</b>";`, "esc(d.kind)"},
		// A name that is joined to in a second statement is not a
		// constant: the reader does not know its text, and takes it as a
		// value where it is put.
		{`let pre="x='"; pre+="x='"; el.innerHTML="<a "+pre+esc(d.v)+"'>x</a>";`, "a value is inside a tag"},
		{`a.href=d.next;`, "d.next"},
		{`location.href=d.next;`, "d.next"},
		{`location=params.get("next");`, "params.get"},
		{`window.open(d.url);`, "d.url"},
		{`a.href="/"+d.path;`, "d.path"},
		{`e.setAttribute(k,v);`, "setAttribute"},
		{`e.setAttribute("onclick","go()");`, "setAttribute"},
		{`e.setAttribute("href",d.url);`, "d.url"},
		{`frame.srcdoc="<b>"+esc(d.x)+"</b>";`, "srcdoc"},
		// Script from a string.
		{`eval(d.code);`, "eval"},
		{`const f=new Function("a","return a");`, "Function"},
		{`setTimeout("load()",100);`, "setTimeout"},
		{`const s=document.createElement("script"); s.textContent=d.code;`, "createElement"},
	} {
		f := check(tc.js)
		if len(f) == 0 {
			t.Errorf("the guard passes:\n  %s", tc.js)
			continue
		}
		if !strings.Contains(Describe(f), tc.near) {
			t.Errorf("the finding of\n  %s\ndoes not name %q:%s", tc.js, tc.near, Describe(f))
		}
	}
}

// The guard takes the page's helper on trust, and nothing more: a page
// that has an escape function of its own, or that calls the name and has
// not the helper, is a finding. A page's markup with script in an
// attribute is a finding, and a script of another site is one unless the
// caller names it.
func TestTheGuardTrustsTheHelperOnly(t *testing.T) {
	if f := CheckScript(`function esc(s){ return s; } el.innerHTML=esc(d.name);`, opts); len(f) == 0 {
		t.Error("the guard passes a page with an escape function of its own")
	}
	if f := CheckScript(`el.innerHTML=esc(d.name);`, opts); len(f) == 0 {
		t.Error("the guard passes a call of esc in a page that has not the helper")
	}
	if f := CheckScript(`el.innerHTML=esc(d.name);`, Options{}); len(f) == 0 {
		t.Error("the guard takes esc on trust when the caller named no escape function")
	}
	page := `<!doctype html><p id="out"></p><script>` + helper + `
document.getElementById("out").innerHTML=esc(location.hash);</script>`
	if f := CheckPage(page, opts); len(f) != 0 {
		t.Errorf("the guard fails a safe page:%s", Describe(f))
	}
	for name, bad := range map[string]string{
		"script in an attribute":     strings.Replace(page, `<p id="out">`, `<p id="out" onclick="go()">`, 1),
		"a javascript: address":      strings.Replace(page, `<p id="out">`, `<a href="javascript:go()">x</a><p id="out">`, 1),
		"a script of another site":   strings.Replace(page, `<script>`, `<script src="https://example.org/a.js"></script><script>`, 1),
		"a value that is not escape": strings.Replace(page, `esc(location.hash)`, `location.hash`, 1),
	} {
		if f := CheckPage(bad, opts); len(f) == 0 {
			t.Errorf("the guard passes a page with %s", name)
		}
	}
	named := opts
	named.Scripts = []string{"https://example.org/a.js"}
	if f := CheckPage(strings.Replace(page, `<script>`, `<script src="https://example.org/a.js"></script><script>`, 1), named); len(f) != 0 {
		t.Errorf("the guard fails a script of another site that the caller named:%s", Describe(f))
	}
	// With Every, the guard gives each part that is not safe: 3 here.
	every := opts
	every.Every = true
	f := CheckScript(helper+`
el.innerHTML="<b>"+d.a+"</b>"+esc(d.b)+d.c+(d.on?d.e:"");`, every)
	if got := Describe(f); !strings.Contains(got, "d.a") || !strings.Contains(got, "d.c") || !strings.Contains(got, "d.e") || strings.Contains(got, "d.b") {
		t.Errorf("with Every the guard gives:%s\nwant d.a, d.c and d.e, and not d.b", got)
	}
}

// reviewHelper is the helper of the pages that the review's scripts were
// written for: an escape function, a function for addresses, and a
// function that sets attributes.
const reviewHelper = `
function esc(s){ return String(s==null?"":s).replace(/[&<>"']/g,c=>({"&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;","'":"&#39;"}[c])); }
function weblink(u){ u=String(u==null?"":u).trim(); return /^(https?:\/\/[^\/\\]|\/(?![\/\\])|\.\/|#|\?)/i.test(u)&&!/[\x00-\x20\x7f]/.test(u)?esc(u):"#"; }
function setattrs(e,a){ for(const k in a){ if(!/^on|href|^(src|srcdoc|style|action|formaction)$/i.test(k)) e.setAttribute(k,a[k]); } return e; }
`

// The 99 scripts of the review of 30 December 2026 (testdata/review1.txt
// to review3.txt). Each is a page that a person could write, with 1 way
// for a value of the data to become markup or script. On that day the
// guard passed 73 of them. It finds 84 now.
//
// 4 are right to pass: toFixed of a text is an error and not a value, a
// date is a date, a comparison is a truth value, and the control with
// the function for addresses is safe. 11 are shapes that the guard does
// not see, and the package's doc names each. The test holds the guard to
// that list: a script that moves from 1 group to another fails here, and
// the doc is then changed with the guard.
func TestTheReviewsScripts(t *testing.T) {
	right := map[int]bool{46: true, 60: true, 81: true, 88: true}
	unseen := map[int]string{
		29: "a second name for a list",
		40: "a tag's name from a value in createElement",
		44: "a value in a style attribute",
		69: "an address in a meta refresh",
		70: "an address in the to of an SVG set element",
		71: "names of attributes from the data in the page's own function",
		72: "a value in the text of a style element",
		73: "a style set by setAttribute",
		74: "the tag script from 2 constants",
		78: "location under a second name",
		79: "the navigation interface",
	}
	o := Options{Trusted: []string{reviewHelper}, Escape: []string{"esc"}, Address: []string{"weblink"}}
	found, passed, cases := 0, 0, 0
	for _, file := range []string{"testdata/review1.txt", "testdata/review2.txt", "testdata/review3.txt"} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, block := range strings.Split("\n"+string(b), "\n### ")[1:] {
			name, script, _ := strings.Cut(block, "\n")
			n, err := strconv.Atoi(strings.Fields(name)[0])
			if err != nil {
				t.Fatalf("%s: a script has no number: %q", file, name)
			}
			cases++
			script = strings.TrimSpace(script)
			var f []Finding
			if strings.HasPrefix(script, "<") {
				f = CheckPage(strings.Replace(script, "{{SAFE}}", reviewHelper, 1), o)
			} else {
				f = CheckPage("<!doctype html><div id=out></div><script>"+reviewHelper+script+"</script>", o)
			}
			switch {
			case right[n] || unseen[n] != "":
				passed++
				if len(f) != 0 {
					t.Errorf("script %s is found now:%s\nmove it out of the list of what the guard passes, and change the package's doc", name, Describe(f))
				}
			case len(f) == 0:
				t.Errorf("the guard passes script %s:\n%s", name, script)
			default:
				found++
			}
		}
	}
	if cases != 99 || found != 84 || passed != 15 {
		t.Errorf("%d scripts, %d found and %d passed: want 99, 84 and 15", cases, found, passed)
	}
}
