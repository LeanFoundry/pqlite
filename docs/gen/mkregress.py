"""Generates docs/regress.html.

Inputs: tests/results/regress/first/summary.tsv and server.log (a complete
`make qa-regress` run), tests/regress/status.tsv, docs/gen/data/page-style.html
and page-script.html, and the chart style in docs/gen/mkperf.py.
Run from anywhere:  python3 -I docs/gen/mkregress.py [--commit HASH] [--date YYYY-MM-DD]
The commit of the run is read from the subject of the last commit of
tests/regress/baseline.tsv ("... from the run at HASH ..."), and the date from
the modification time of the run's `done` file; the options override them.
The Zitadel figures are constants below: they come from the output of `make qa-zitadel`.
"""
import csv, re, html, collections, subprocess, pathlib, argparse, datetime, sys
ROOT = pathlib.Path(__file__).resolve().parents[2]
R = str(ROOT) + '/'
RUN = R + 'tests/results/regress/first/'
S = list(csv.DictReader(open(RUN+'summary.tsv'), delimiter='\t'))
T = {r['test']: r for r in csv.DictReader(open(R+'tests/regress/status.tsv'), delimiter='\t')}
ap = argparse.ArgumentParser()
ap.add_argument('--commit')
ap.add_argument('--date')
args = ap.parse_args()
commit = args.commit
if not commit:
    subject = subprocess.check_output(['git', '-C', R, 'log', '-1', '--format=%s', '--', 'tests/regress/baseline.tsv'], text=True)
    m = re.search(r'from the run at ([0-9a-f]{7,40})', subject)
    if not m:
        sys.exit('mkregress: no "from the run at HASH" in the last commit of tests/regress/baseline.tsv; pass --commit')
    commit = m.group(1)
rundate = args.date or datetime.date.fromtimestamp(pathlib.Path(RUN + 'done').stat().st_mtime).isoformat()
ZITADEL = {'version': 'v4.21.0', 'date': '2026-12-18', 'statements': 4343, 'failures': 0}  # make qa-zitadel
css = open(R+'docs/gen/data/page-style.html').read()
script = open(R+'docs/gen/data/page-script.html').read()
CHARTCSS = open(R+'docs/gen/mkperf.py').read().split("CHARTCSS='''")[1].split("'''")[0]
e = html.escape
f = lambda n: f'{n:,}'
pct = lambda p, c: f'{p*100/c:.1f}%' if c else '–'

TIERS = [('A1','Scalar types and basics'),('A2','Core queries, DML and transactions'),('A3','Ranges, geometry, JSON, jsonpath'),
 ('A4','Platform-specific expected output'),('B1','DDL, constraints and catalog objects'),('B2','Roles and privileges'),
 ('B3','PL/pgSQL, triggers, rules'),('B4','Inheritance and partitioning'),('B5','psql and catalog self-checks'),
 ('X1','Planner output (EXPLAIN)'),('X2','Index access-method internals'),('X3','Replication, foreign data, tablespaces'),
 ('X4','Full-text search'),('X5','Row-level security'),('X6','Multi-version concurrency internals')]
PLANNED = {'A':'planned','B':'planned','X4':'planned','X5':'deferred'}
agg = collections.defaultdict(lambda: [0,0,0,0])
for r in S:
    a = agg[T[r['test']]['tier']]; a[0]+=1; a[1]+=int(r['chunks']); a[2]+=int(r['passed']); a[3]+= r['m1']=='yes'
tot = [sum(x) for x in zip(*agg.values())]
explain = sum(int(r['EXPLAIN']) for r in S)
m1 = [r['test'] for r in S if r['m1']=='yes']
secs = sum(float(r['seconds']) for r in S)
base = {r['test']: int(r['passed']) for r in csv.DictReader(open(R+'tests/regress/baseline.tsv'), delimiter='\t')}
fewer = [r['test'] for r in S if int(r['passed']) < base.get(r['test'], 0)]
share = lambda k: f'{agg[k][2]*100/agg[k][1]:.0f}%'

# chart: one bar per tier, share of chunks that pass; PostgreSQL 18.7 at 100%
W, L, top, bh, gap = 880, 300, 46, 18, 8
X = lambda p: L + p*(W-L-60)
h = top + len(TIERS)*(bh+gap) + 24
svg = [f'<svg viewBox="0 0 {W} {h}" role="img" aria-label="Share of output chunks that pass, per tier; the table below holds the numbers">',
       f'<text x="0" y="14" class="ct">Output chunks that match PostgreSQL, per tier</text>']
for g in (0, .25, .5, .75, 1):
    svg.append(f'<line class="cg" x1="{X(g)}" x2="{X(g)}" y1="{top-6}" y2="{h-18}"/><text x="{X(g)}" y="{top-10}" class="cv" text-anchor="middle">{int(g*100)}%</text>')
svg.append(f'<line class="cref" x1="{X(1)}" x2="{X(1)}" y1="{top-6}" y2="{h-18}"/><text x="{X(1)}" y="{h-0}" class="cv" text-anchor="middle">PostgreSQL 18.7</text>')
for i, (k, name) in enumerate(TIERS):
    a = agg[k]; p = a[2]/a[1]; y = top + i*(bh+gap); w = max(X(p)-L, 1)
    svg.append(f'<text x="{L-10}" y="{y+bh/2+4}" class="cl" text-anchor="end">{k} {e(name)}</text>')
    svg.append(f'<path d="M{L},{y}H{L+w-4:.1f}a4 4 0 0 1 4 4v{bh-8}a4 4 0 0 1-4 4H{L}Z" fill="var(--s1)"><title>{k}: {f(a[2])} of {f(a[1])} chunks, {p*100:.1f}%</title></path>')
    svg.append(f'<text x="{L+w+6:.1f}" y="{y+bh/2+4}" class="cv">{p*100:.0f}%</text>')
svg.append('</svg>')

def table(head, rows, num=()):
    a = lambda i: ' style="text-align:right;font-variant-numeric:tabular-nums"' if i in num else ''
    return ('<div class="scroll"><table><thead><tr>' + ''.join(f'<th{a(i)}>{x}</th>' for i, x in enumerate(head)) + '</tr></thead><tbody>'
            + ''.join('<tr>' + ''.join(f'<td{a(i)}>{x}</td>' for i, x in enumerate(r)) + '</tr>' for r in rows) + '</tbody></table></div>')

tier_rows = []
for k, name in TIERS:
    a = agg[k]
    tier_rows.append([k, e(name), PLANNED.get(k, PLANNED.get(k[0], 'not planned')), a[0], f(a[1]), f(a[2]), pct(a[2], a[1])])
tier_rows.append(['<b>All</b>', '', '', tot[0], f(tot[1]), f(tot[2]), f'<b>{pct(tot[2], tot[1])}</b>'])

# refused features, counted in the server log
log = open(RUN+'server.log', errors='replace').read()
cnt = collections.Counter(re.sub(r' \(SQLSTATE.*', '', m) for m in re.findall(r'ERROR:  (.* is not supported in pqlite yet.*)', log))
used = []
def c(*pats):
    used.append(pats)
    return sum(n for m, n in cnt.items() if any(p in m for p in pats))
gaps = [
 ('EXPLAIN', c('EXPLAIN'), 'SQLite plans differently; PostgreSQL plan text cannot be reproduced. Not planned.'),
 ('Set-returning functions in the select list or <code>FROM</code> in some forms (e.g. <code>generate_series</code> in a CTE)', c('set-returning function','does not return a set'), 'Partly done; the rest later.'),
 ('PL/pgSQL statement forms that pqlite does not run', c('statement is not supported'), '<code>FOR</code> over a query and cursors work; the rest later.'),
 ('Roles: <code>SET ROLE</code>, <code>ALTER ROLE … SET</code>, <code>REASSIGN OWNED</code>, <code>DROP OWNED</code>, <code>ALTER DEFAULT PRIVILEGES</code>; row-level security: <code>CREATE POLICY</code>', c('ROLE','POLICY','OWNED','DEFAULT PRIVILEGES','GRANTED BY'), 'Roles are catalog rows: no login, no privileges. Row-level security deferred.'),
 ('Table inheritance, <code>PARTITION BY HASH</code>, some <code>ALTER TABLE</code> forms on partitioned tables', c('inheritance','PARTITION BY','partitioned'), '<code>LIST</code> and <code>RANGE</code> partitioning, sub-partitions, <code>ATTACH</code> and <code>DETACH PARTITION</code> work; the rest later.'),
 ('<code>MERGE</code> forms that stay refused', c('MERGE'), '<code>MERGE</code> works; a few forms later.'),
 ('Changing views, <code>CREATE RULE</code>', c('changing the view','RULE'), 'Later.'),
 ('Range and multirange types', c('range'), 'Later.'),
 ('Full-text search: <code>tsvector</code>, <code>tsquery</code>, <code>regconfig</code>', c('tsvector','tsquery','regconfig'), 'Later.'),
 ('<code>CREATE AGGREGATE</code>, <code>CREATE STATISTICS</code>, <code>REINDEX</code>', c('AGGREGATE','STATISTICS','REINDEX'), 'Later.'),
 ('Publications, subscriptions, foreign data, tablespaces', c('PUBLICATION','SUBSCRIPTION','FOREIGN','TABLESPACE'), 'Not planned: no replication in a single-file server.'),
]
missing = len(re.findall(r'ERROR:  relation "[^"]*" does not exist', log))
gaps.sort(key=lambda g: -g[1])
# a row that counts 0 or two rows that count one message are a pattern gone stale: say so
for pats in used:
    for p_ in pats:
        if not any(p_ in m for m in cnt): print(f'mkregress: no message holds "{p_}"', file=sys.stderr)
for m in cnt:
    if sum(any(p_ in m for p_ in pats) for pats in used) > 1: print(f'mkregress: counted in two rows: {m}', file=sys.stderr)

works = ['numeric','int4','float8','uuid','enum','date','interval','timestamptz','horology','transactions','select','plpgsql','jsonb','arrays','alter_table','join','triggers']
byname = {r['test']: r for r in S}
work_rows = [[f'<code>{t}</code>', f(int(byname[t]['passed'])), f(int(byname[t]['chunks'])), pct(int(byname[t]['passed']), int(byname[t]['chunks']))] for t in works]

all_rows = sorted(S, key=lambda r: (T[r['test']]['tier'], r['test']))
test_rows = [[f'<code>{r["test"]}</code>', T[r['test']]['tier'], f(int(r['chunks'])), f(int(r['passed'])), pct(int(r['passed']), int(r['chunks'])), 'yes' if r['m1']=='yes' else ''] for r in all_rows]

secs_ = [('result','Result'),('method','How it is scored'),('tiers','By tier'),('works','What works'),('gaps','What does not work yet'),('zitadel','Zitadel'),('tests','All tests')]
baseline_note = ('The run matches <code>tests/regress/baseline.tsv</code>: no test passes fewer chunks than recorded.' if not fewer else
                 f'{len(fewer)} tests pass fewer chunks than <code>tests/regress/baseline.tsv</code> records: ' + ', '.join(f'<code>{t}</code>' for t in fewer) + '.')
body = f'''<h1>PostgreSQL regression suite</h1>
<h2 id="result">Result</h2>
{table(['', 'Output chunks that pass', 'Files identical to the expected output'], [
 ['PostgreSQL 18.7', '100%', '235 of 235'],
 ['pqlite', f'{pct(tot[2], tot[1])} ({f(tot[2])} of {f(tot[1])})', f'{tot[3]} of 235']], num=(1, 2))}
<p>Run on {rundate} at commit <code>{commit}</code> with <code>make qa-regress</code>: all 235 files of PostgreSQL 18.7&#39;s <code>parallel_schedule</code>, {secs/60:.0f} minutes. {baseline_note}</p>
<h2 id="method">How it is scored</h2>
<ul>
<li>The expected output is PostgreSQL&#39;s own: <code>tests/regress/pg18/expected/*.out</code>, vendored unchanged from tag <code>REL_18_7</code>. They are what PostgreSQL 18.7 prints, so PostgreSQL passes all 235 files; its build farm runs this suite on every commit. Not rerun here: that needs a PostgreSQL source build with its <code>regress</code> C library.</li>
<li>A <b>chunk</b> is one statement plus what psql printed for it, including an expected error. It passes when the output is identical, or holds the same rows in another order and the statement has no <code>ORDER BY</code>.</li>
<li>A file passes only when every byte matches, as <code>pg_regress</code> decides. One differing statement fails the whole file, so the chunk share is the useful measure.</li>
<li>A refused statement often fails the chunks after it too: a table it should have created is missing ({f(missing)} errors read <i>relation does not exist</i>).</li>
</ul>
<h2 id="tiers">By tier</h2>
<div class="chart">{''.join(svg)}</div>
{table(['Tier', 'Content', 'pqlite plan', 'Files', 'Chunks', 'Pass', 'Share'], tier_rows, num=(3, 4, 5, 6))}
<p>{f(explain)} failing chunks are <code>EXPLAIN</code> output, which pqlite does not produce.</p>
<h2 id="works">What works</h2>
<p>Scalar types and their functions pass {share('A1')} (tier A1); psql and the catalog checks {share('B5')} (B5). The files closest to PostgreSQL:</p>
{table(['Test', 'Pass', 'Chunks', 'Share'], work_rows, num=(1, 2, 3))}
<p>Identical to PostgreSQL byte for byte: {', '.join(f'<code>{t}</code>' for t in m1)}.</p>
<h2 id="gaps">What does not work yet</h2>
<p>Statements refused with <i>is not supported in pqlite yet</i> (SQLSTATE 0A000), counted in the server log of the run:</p>
{table(['Feature', 'Refused statements', 'Status'], [[g[0], f(g[1]), g[2]] for g in gaps], num=(1,))}
<h2 id="zitadel">Zitadel</h2>
<p>Zitadel {ZITADEL['version']} runs on pqlite:</p>
<ul>
<li><code>make qa-zitadel</code>, checked on {ZITADEL['date']}: records <code>zitadel start-from-init</code> against PostgreSQL 18 in docker, then replays the {f(ZITADEL['statements'])} statements Zitadel sent on pqlite, {ZITADEL['failures']} failures.</li>
<li>By hand on 2026-12-09, at commit <code>2e3ccc8</code>: <code>zitadel start-from-init</code> creates its schema and starts; the console works for login, password change, projects, roles, OIDC applications, users and user grants; the OIDC code flow works for authorize, token, refresh, userinfo and introspect.</li>
<li>Rechecked by hand on 2026-12-10 at commit <code>9b068e3</code>: setup, console login and password change, projects and roles, and v2 users. A v2 session created at once after its user fails with <i>User could not be found</i>: pqlite commits Zitadel&#39;s projections one after another, later than PostgreSQL (<a href="differences.md">differences.md</a>, <i>Write transactions of different sessions run one after another</i>).</li>
</ul>
<p>The PostgreSQL features Zitadel needs, all of which pqlite now implements:</p>
{table(['Area', 'What Zitadel uses'], [
 ['PL/pgSQL', '<code>DO</code> blocks and functions with loops, <code>RETURN QUERY</code>, <code>SETOF</code> and <code>OUT</code> results, <code>EXECUTE … INTO … USING</code>, <code>format()</code>, <code>RAISE</code>, <code>EXCEPTION WHEN</code>'],
 ['Triggers', 'Row and statement triggers, <code>BEFORE</code> and <code>AFTER</code>, <code>WHEN</code>, <code>TRUNCATE</code> triggers, <code>TG_OP</code>, <code>TG_ARGV</code>, <code>UPDATE OF</code>'],
 ['Types', 'Composite types and arrays of them (<code>ROW(…)::t</code>, <code>unnest(t[])</code>, <code>(x).f</code>), <code>jsonb</code> and <code>jsonb[]</code>, <code>bit(n)</code> with <code>get_bit</code>'],
 ['Tables', 'Stored generated columns, <code>PARTITION BY LIST</code> with <code>DEFAULT</code> partitions, unlogged tables'],
 ['Locking', '<code>SELECT … FOR UPDATE</code> and <code>FOR NO KEY UPDATE</code>, <code>LOCK TABLE … IN SHARE MODE</code>, advisory locks keyed by <code>hashtext()</code>'],
 ['Queries', 'Row-value comparison <code>(a, b) &gt; (x, y)</code> for keyset paging, <code>INSERT … ON CONFLICT</code>, data-modifying <code>WITH</code>, <code>COPY</code>'],
 ['Catalog', '<code>pg_notify</code>, <code>pg_tables</code>, <code>information_schema.views</code>, <code>GRANT … ON ALL TABLES IN SCHEMA</code> (accepted and ignored: no privilege is checked)'],
])}
<p>Zitadel passes while the suite scores {pct(tot[2], tot[1])}: the suite tests every feature, and most of what fails (EXPLAIN, row-level security, range types, full-text search, <code>CREATE RULE</code>) is not something Zitadel uses.</p>
<h2 id="tests">All tests</h2>
<p>Tier as in <a href="#tiers">By tier</a>; <i>Identical</i> marks a file that matches byte for byte.</p>
{table(['Test', 'Tier', 'Chunks', 'Pass', 'Share', 'Identical'], test_rows, num=(2, 3, 4))}
'''
nav = ''.join(f'<li><a href="#{a}">{t}</a></li>' for a, t in secs_)
(ROOT/'docs'/'regress.html').write_text(f'''<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Regression suite - pqlite</title>
{css}
<style>{CHARTCSS.replace('<style>','').replace('</style>','')}</style>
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
</html>''')
print(tot, [(g[0][:30], g[1]) for g in gaps])
