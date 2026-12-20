"""Generates docs/performance.html.

Inputs: docs/gen/data/page-style.html and page-script.html (the page style and
script shared with docs/regress.html); every measured figure is a literal in
this file (the run of 2026-12-09, see the Method section of the page).
Run from anywhere:  python3 -I docs/gen/mkperf.py
"""
import pathlib
ROOT = pathlib.Path(__file__).resolve().parents[2]
DATA = ROOT / 'docs' / 'gen' / 'data'
css=(DATA/'page-style.html').read_text()
script=(DATA/'page-script.html').read_text()
def table(head, rows, num=True):
    h=''.join(f'<th>{c}</th>' for c in head)
    b=''.join('<tr>'+''.join(f'<td>{c}</td>' for c in r)+'</tr>' for r in rows)
    return f'<div class="scroll"><table class="{"num" if num else ""}"><thead><tr>{h}</tr></thead><tbody>{b}</tbody></table></div>'
def f(x,d=0): return f'{x:,.{d}f}'
def pct(x,base): return f'{round(x/base*100)}%'
S,PM,PL,PG='SQLite in-process','pqlite, modernc','pqlite, liustack','PostgreSQL'
T=[PG,PL,PM,S]
# throughput: (median, lo, hi) for 1 and 8 clients
W={S:[(314,211,321),(307,301,310)],PM:[(200,199,202),(217,217,221)],PL:[(319,312,325),(363,361,372)],PG:[(333,298,351),(468,467,469)]}
R={S:[(153642,152738,154200),(354899,354716,361409)],PM:[(4086,4064,4096),(37576,37286,37609)],PL:[(4662,4649,4676),(35489,35325,35548)],PG:[(5727,5722,5754),(47556,47220,48005)]}
def tput(D):
    rows=[]
    for t in T:
        cells=[]
        for k in (0,1):
            m,lo,hi=D[t][k]; cells.append(f'{f(m)} ({f(lo)}–{f(hi)})'+('' if t==PG else f', {pct(m,D[PG][k][0])}'))
        rows.append((t,*cells))
    return table(['Target','1 client','8 clients'],rows)
# resources per clients: cores, server us, client us (None = same process), peak memory.current, anon, shmem
RW={S:[(0.12,387.7,None,33.2,11.4,0),(0.12,399.7,None,35.9,14.1,0)],
    PM:[(0.36,1803.9,938.5,30.6,13.7,0),(0.36,1640.1,843.0,32.3,15.2,0)],
    PL:[(0.41,1278.4,911.2,29.3,12.2,0),(0.43,1189.6,845.9,31.5,14.2,0)],
    PG:[(0.21,629.3,903.8,64.0,7.1,20.5),(0.42,903.6,824.4,64.0,17.2,20.6)]}
RR={S:[(1.47,9.6,None,35.2,13.4,0),(4.56,12.9,None,63.8,43.7,0)],
    PM:[(1.02,248.9,129.5,35.4,18.3,0),(2.33,62.4,55.8,43.0,29.9,0)],
    PL:[(0.72,154.3,129.1,34.1,16.6,0),(2.22,62.4,58.8,36.9,23.6,0)],
    PG:[(0.47,80.9,124.0,57.3,9.2,20.6),(2.05,42.8,56.0,64.0,16.7,20.7)]}
def tot(r): return r[1]+(r[2] or 0)
def proc(r): return r[4]+r[5]
def res(D,k):
    rows=[]
    b=D[PG][k]
    for t in T:
        r=D[t][k]
        p=lambda x,y: '' if t==PG else f' ({pct(x,y)})'
        rows.append((t,f(tot(r),0)+p(tot(r),tot(b)),f(r[1],0),'—' if r[2] is None else f(r[2],0),f(r[0],2),
                     f(r[3],1)+p(r[3],b[3]),f(proc(r),1)+p(proc(r),proc(b))))
    return table(['Target','Total CPU µs/tx','Server','Client','Server cores','Peak memory MB','Process memory MB'],rows)
ID={S:(25.3,5.7,0,64.0,19.2),PM:(22.0,9.8,0,43.2,13.5),PL:(20.6,8.4,0,37.3,13.5),PG:(57.5,5.5,20.5,64.0,71.2)}
def idle():
    rows=[]
    for t in T:
        a,b=ID[t],ID[PG]; p=lambda x,y: '' if t==PG else f' ({pct(x,y)})'
        rows.append((t,f(a[0],1)+p(a[0],b[0]),f(a[1]+a[2],1)+p(a[1]+a[2],b[1]+b[2]),f(a[3],1)+p(a[3],b[3]),f(a[4],1)+p(a[4],b[4])))
    return table(['Target','Idle memory MB','Idle process memory MB','Peak memory MB, whole round','Disk MB'],rows)
BIN={S:(10.2,'static Go program: modernc and the Go runtime'),PM:(22.4,'static'),PL:(23.4,'static'),PG:(69.3,'<code>postgres</code> 10.5 MB and 39 shared libraries 58.8 MB')}
def bins():
    return table(['Target','Size MB','Made of'],[(t,f(BIN[t][0],1)+('' if t==PG else f' ({pct(BIN[t][0],BIN[PG][0])})'),BIN[t][1]) for t in T],num=False)
SW=[('128 MB','32 MB','361','480','5,857','48,324'),('96 MB','24 MB','360','468','5,795','48,386'),
    ('64 MB','16 MB','352','480','5,778','48,403'),('48 MB','12 MB','350','474','5,565','43,036')]
# derived figures for the findings
wr=lambda t,k: W[t][k][0]; rd=lambda t,k: R[t][k][0]
cpuw=lambda t,k: pct(tot(RW[t][k]),tot(RW[PG][k])); cpur=lambda t,k: pct(tot(RR[t][k]),tot(RR[PG][k]))

def chart():
    # Two panels of grouped horizontal bars: each pqlite build as a share of PostgreSQL (100%).
    pk=lambda t: ID[t][3]
    speed=[('Writes/s, 1 client',lambda t: wr(t,0)/wr(PG,0)),('Writes/s, 8 clients',lambda t: wr(t,1)/wr(PG,1)),
           ('Reads/s, 1 client',lambda t: rd(t,0)/rd(PG,0)),('Reads/s, 8 clients',lambda t: rd(t,1)/rd(PG,1))]
    cost=[('CPU per write, 1 client',lambda t: tot(RW[t][0])/tot(RW[PG][0])),('CPU per write, 8 clients',lambda t: tot(RW[t][1])/tot(RW[PG][1])),
          ('CPU per read, 1 client',lambda t: tot(RR[t][0])/tot(RR[PG][0])),('CPU per read, 8 clients',lambda t: tot(RR[t][1])/tot(RR[PG][1])),
          ('Peak memory',lambda t: pk(t)/pk(PG)),('Idle memory',lambda t: ID[t][0]/ID[PG][0]),
          ('Disk',lambda t: ID[t][4]/ID[PG][4]),('Binary',lambda t: BIN[t][0]/BIN[PG][0])]
    series=[(PL,'var(--s1)','liustack'),(PM,'var(--s2)','modernc')]
    W_,L,R_,bh,gap,rg=880,190,60,9,2,12
    x=lambda v: L+(W_-L-R_)*min(v,2)/2
    out=[]
    def panel(title,rows,y0):
        o=[f'<text x="0" y="{y0}" class="ct">{title}</text>']
        y=y0+16; top=y
        for name,fn in rows:
            o.append(f'<text x="{L-10}" y="{y+bh+gap/2+4}" class="cl" text-anchor="end">{name}</text>')
            for i,(t,col,lab) in enumerate(series):
                v=fn(t); yy=y+i*(bh+gap); x1=x(v)
                o.append(f'<path d="M{L},{yy}H{x1-4}a4 4 0 0 1 4 4v{bh-8}a4 4 0 0 1-4 4H{L}Z" fill="{col}"><title>{lab}: {round(v*100)}% of PostgreSQL</title></path>')
                o.append(f'<text x="{x1+5}" y="{yy+bh-1}" class="cv">{round(v*100)}%</text>')
            y+=2*bh+gap+rg
        for v,lab in ((0,'0%'),(1,'PostgreSQL 100%'),(2,'200%')):
            o.append(f'<line x1="{x(v)}" x2="{x(v)}" y1="{top-4}" y2="{y-rg+4}" class="{"cref" if v==1 else "cg"}"/>')
            o.append(f'<text x="{x(v)}" y="{y-rg+18}" class="cv" text-anchor="middle">{lab}</text>')
        return o,y+18
    o1,y=panel('Speed: higher is better',speed,14)
    o2,y=panel('Cost: lower is better',cost,y+14)
    leg=''.join(f'<rect x="{L+i*120}" y="{y+4}" width="12" height="12" rx="3" fill="{c}"/><text x="{L+i*120+18}" y="{y+14}" class="cl">pqlite, {lab}</text>' for i,(t,c,lab) in enumerate(series))
    return (f'<figure class="chart"><svg viewBox="0 0 {W_} {y+24}" role="img" aria-label="pqlite as a share of PostgreSQL; the tables below hold the numbers">'
            +''.join(o1+o2)+leg+'</svg></figure>')
secs=[('setup','Setup',2),('pg-limit','PostgreSQL memory limit',3),('findings','Findings',2),('throughput','Throughput',2),('write','Write: TPC-B transaction',3),('read','Read: point select',3),
      ('resources','Resource usage',2),('res-write1','Writes, 1 client',3),('res-write8','Writes, 8 clients',3),('res-read1','Reads, 1 client',3),('res-read8','Reads, 8 clients',3),('idle','Idle, peak and disk',3),
      ('binary','Binary size',2),('sync','Why liustack writes faster',2),('method','Method',2),('open','Not measured',2)]
nav=''.join(f'<li><a href="#{a}">{t}</a></li>' if l==2 else f'<li style="padding-left:14px"><a href="#{a}">{t}</a></li>' for a,t,l in secs)
body=f'''
<h1>pqlite performance: SQLite, pqlite and PostgreSQL</h1>
<h2 id="setup">Setup</h2>
{table(['Target','What runs','Memory limit'],[
('PostgreSQL 18.7','Container <code>postgres:18-bookworm</code> with <code>shared_buffers=16MB</code>, <code>max_connections=20</code>, <code>work_mem=1MB</code>; clients over loopback.','64 MB'),
(PL,'<code>pqlite serve</code> built from branch <code>master</code> 066ec34, on the liustack driver, with <code>pqlite.memory_limit=64MB</code>; clients over loopback.','64 MB, as PostgreSQL'),
(PM,'The same server built from branch <code>modernc</code> 27395f7, on the modernc driver.','64 MB, as PostgreSQL'),
(S,'One Go process with modernc.org/sqlite v1.63.0 (SQLite 3.54.1) and pqlite&#39;s pragmas; engine and client share the process.','64 MB, as PostgreSQL')],num=False)}
<p>Every target syncs each commit to disk. Percentages: share of PostgreSQL.</p>
<h3 id="pg-limit">PostgreSQL memory limit</h3>
<ul>
<li>64 MB is the smallest limit that keeps every rate within 3% of 128 MB; 48 MB loses 11% of reads at 8 clients.</li>
<li>pqlite peaked at 43 MB with 128 MB, so SQLite and pqlite get the same 64 MB.</li>
<li>Sweep: 1 round, 3 s per cell, <code>shared_buffers</code> a quarter of the limit.</li>
</ul>
{table(['Limit','shared_buffers','Writes/s, 1 client','Writes/s, 8 clients','Reads/s, 1 client','Reads/s, 8 clients'],SW)}
<h2 id="findings">Findings</h2>
{chart()}
<ul>
<li>Writes trail PostgreSQL more at 8 clients: pqlite commits through one writer; PostgreSQL syncs several commits at once.</li>
<li>liustack writes faster than modernc because it syncs with <code>fdatasync</code> (<a href="#sync">below</a>).</li>
<li>0 errors and 0 out-of-memory kills.</li>
</ul>
<h2 id="throughput">Throughput</h2>
<p>Median of 3 rounds (range), share of PostgreSQL.</p>
<h3 id="write">Write: TPC-B transaction</h3>
{tput(W)}
<h3 id="read">Read: point select</h3>
{tput(R)}
<h2 id="resources">Resource usage</h2>
<ul>
<li>CPU per transaction: total = server + client (separate cgroups); in-process SQLite has no client.</li>
<li><i>Peak memory</i>: the cgroup&#39;s <code>memory.current</code>, file cache included. <i>Process memory</i>: without the cache, PostgreSQL&#39;s shared buffers included.</li>
<li>Medians of 3 rounds, sampled every 100 ms; share of PostgreSQL in parentheses.</li>
</ul>
<h3 id="res-write1">Writes, 1 client</h3>
{res(RW,0)}
<h3 id="res-write8">Writes, 8 clients</h3>
{res(RW,1)}
<h3 id="res-read1">Reads, 1 client</h3>
{res(RR,0)}
<h3 id="res-read8">Reads, 8 clients</h3>
{res(RR,1)}
<h3 id="idle">Idle, peak and disk</h3>
<ul>
<li>Idle: 10 s after the load, before the workloads.</li>
<li>PostgreSQL (1,407 times) and SQLite (25 times, 8 clients reading) reach 64 MB and reclaim file cache, without an out-of-memory kill; pqlite stays below 44 MB.</li>
</ul>
{idle()}
<h2 id="binary">Binary size</h2>
<ul>
<li>What runs the server. PostgreSQL&#39;s libraries exclude glibc; ICU&#39;s data alone is 31.3 MB.</li>
<li>A full PostgreSQL install adds tools and extensions: 46.6 MB in <code>/usr/lib/postgresql/18</code>, 2.6 MB in <code>/usr/share/postgresql/18</code>.</li>
</ul>
{bins()}
<h2 id="sync">Why liustack writes faster</h2>
<p>A 3 s write run at 1 client of each pqlite build under <code>strace -f -c</code> (rates under strace: 68 and 88 tx/s):</p>
{table(['Build','Transactions','Sync calls','Sync call','Time per sync'],[('modernc','204','222','<code>fsync</code>','808 µs'),('liustack','264','285','<code>fdatasync</code>','391 µs')])}
<ul>
<li>Both builds sync once per commit; the extra calls are initdb and the load.</li>
<li><code>fdatasync</code> skips file metadata, which SQLite&#39;s WAL does not need, and takes half the time.</li>
</ul>
<h2 id="method">Method</h2>
<ul>
<li>Workload (pgbench TPC-B): pgbench scale 1, 1 branch, 10 tellers, 100,000 accounts with an 84-character filler. Write: the TPC-B transaction (3 updates, 1 select, 1 insert into history). Read: one account balance by key.</li>
<li>Steps: 1 s warm-up, 6 s measured, 3 rounds on a fresh database each, targets rotated round by round. 2026-12-09: PostgreSQL at 18:09, SQLite at 18:39, pqlite at 20:33.</li>
<li>Host: AMD Ryzen 7 9700X, 8 threads, 15.6 GB, WSL2 (Linux 6.18.54.1), Go 1.27.2. All data on the same ext4 disk. A live Zitadel used another pqlite server on the host during the run (idle).</li>
<li>SQLite: <code>database/sql</code>, WAL, <code>synchronous=FULL</code>, <code>cache_size=-2048</code>, <code>mmap_size=0</code>, <code>BEGIN IMMEDIATE</code>, busy timeout 60 s.</li>
<li>pqlite and PostgreSQL: the same pgx v5 client, one pooled connection per client, prepared statements, READ COMMITTED. pqlite with <code>pqlite.memory_limit=64MB</code> and otherwise its defaults (<code>lock_timeout=30s</code>). PostgreSQL on the host network with its data bind-mounted on the same disk, <code>maintenance_work_mem=16MB</code>, <code>huge_pages=off</code>, <code>fsync=on</code>, <code>synchronous_commit=on</code>, <code>wal_sync_method=fdatasync</code>.</li>
<li>cgroup v2: pqlite and SQLite in cgroups with <code>memory.max</code> and no swap; PostgreSQL&#39;s container in the cgroup its engine creates, read from there.</li>
</ul>
<h2 id="open">Not measured</h2>
<ul><li>Mixed read/write load, more than 8 clients, latency percentiles.</li>
<li>Variance across days: each cell is one run of 3 rounds.</li>
<li>liustack with a retrained PGO profile.</li></ul>
'''
CHARTCSS='''<style>
:root{--s1:#257de0;--s2:#f47230}
@media (prefers-color-scheme: dark){:root{--s1:#338ced;--s2:#e76624}}
.chart{margin:16px 0}.chart svg{width:100%;max-width:880px;height:auto}
.chart .ct{fill:var(--fg);font-weight:600;font-size:14px}.chart .cl{fill:var(--fg);font-size:12px}.chart .cv{fill:var(--muted);font-size:11px}
.chart .cg{stroke:var(--border)}.chart .cref{stroke:var(--muted);stroke-dasharray:3 3}
</style>'''
html=f'''<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Performance - pqlite</title>
{css}
{CHARTCSS}
</head>
<body>
<button class="nav-toggle" id="nav-toggle" type="button" aria-controls="toc">Hide contents</button>
<div class="layout">
<nav class="toc" id="toc" aria-label="Contents">
<div class="brand">pqlite</div>
<ul>{nav}</ul>
</nav>
<main>{body}</main>
</div>
{script}
</body>
</html>'''
(ROOT/'docs'/'performance.html').write_text(html)
