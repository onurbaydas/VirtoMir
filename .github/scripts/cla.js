// Contributor License Agreement check, run by .github/workflows/cla.yml through actions/github-script.
//
// Every author of a pull request's commits signs CLA.md once, by commenting SIGN_TEXT on the pull
// request. Signatures live in signatures/version1/cla.json on the "cla-signatures" branch, in the
// format the earlier contributor-assistant action wrote, so existing signatures keep counting.
//
// pull_request_target opened/synchronize: fail the check while an author has not signed, and keep
//   one comment on the pull request saying who still has to.
// issue_comment SIGN_TEXT or "recheck": record the signature, then re-run the pull request's last
//   check so its status turns green on the pull request itself.
// pull_request_target closed + merged: lock the conversation, so signature comments stay as signed.
//
// Nothing from the pull request is checked out or run; the comment text is only compared.

const SIGN_TEXT = 'I have read the CLA Document and I hereby sign the CLA';
const RECHECK = 'recheck';
const BRANCH = 'cla-signatures';
const FILE = 'signatures/version1/cla.json';
const MARKER = '<!-- virtomir-cla -->';
const WORKFLOW = 'cla.yml';
const ALLOW = ['onurbaydas'];

const allowed = (login) => ALLOW.includes(login) || login.endsWith('[bot]');

// The authors of the pull request's commits. A commit whose e-mail is linked to no GitHub account
// has no login: it is reported by name and cannot be signed until the author links the e-mail.
async function authors(github, repo, number) {
  const commits = await github.paginate(github.rest.pulls.listCommits, { ...repo, pull_number: number, per_page: 100 });
  const users = new Map();
  const unlinked = new Set();
  for (const c of commits) {
    if (c.author && c.author.login) users.set(c.author.id, { login: c.author.login, id: c.author.id });
    else unlinked.add((c.commit.author && c.commit.author.name) || 'unknown');
  }
  return { users: [...users.values()].filter((u) => !allowed(u.login)), unlinked: [...unlinked] };
}

async function readSignatures(github, repo) {
  try {
    const { data } = await github.rest.repos.getContent({ ...repo, path: FILE, ref: BRANCH });
    const doc = JSON.parse(Buffer.from(data.content, 'base64').toString('utf8'));
    return { doc: { signedContributors: doc.signedContributors || [] }, sha: data.sha };
  } catch (e) {
    if (e.status === 404) return { doc: { signedContributors: [] }, sha: undefined };
    throw e;
  }
}

async function ensureBranch(github, repo) {
  try {
    await github.rest.repos.getBranch({ ...repo, branch: BRANCH });
  } catch (e) {
    if (e.status !== 404) throw e;
    const { data: r } = await github.rest.repos.get(repo);
    const { data: base } = await github.rest.git.getRef({ ...repo, ref: `heads/${r.default_branch}` });
    await github.rest.git.createRef({ ...repo, ref: `refs/heads/${BRANCH}`, sha: base.object.sha });
  }
}

// Adds the signer and commits the file; on a concurrent write (409/422) it reads again and retries.
async function recordSignature(github, repo, entry, number) {
  await ensureBranch(github, repo);
  for (let attempt = 0; attempt < 5; attempt++) {
    const { doc, sha } = await readSignatures(github, repo);
    if (doc.signedContributors.some((s) => s.id === entry.id)) return;
    doc.signedContributors.push(entry);
    try {
      await github.rest.repos.createOrUpdateFileContents({
        ...repo,
        path: FILE,
        branch: BRANCH,
        sha,
        message: `@${entry.name} has signed the CLA in ${repo.owner}/${repo.repo}#${number}`,
        content: Buffer.from(JSON.stringify(doc, null, 2) + '\n').toString('base64'),
      });
      return;
    } catch (e) {
      if (e.status !== 409 && e.status !== 422) throw e;
    }
  }
  throw new Error('could not record the signature: the signatures file kept changing');
}

function commentBody(repo, unsigned, unlinked) {
  const doc = `https://github.com/${repo.owner}/${repo.repo}/blob/main/CLA.md`;
  if (!unsigned.length && !unlinked.length) {
    return `${MARKER}\nAll contributors have signed the [Contributor License Agreement](${doc}). Thank you!`;
  }
  const lines = [
    MARKER,
    `Thank you for your contribution! Before it can be merged, please read the [Contributor License Agreement](${doc}) and sign it by commenting below with this sentence. You only need to do this once.`,
    '',
    '```',
    SIGN_TEXT,
    '```',
    '',
  ];
  if (unsigned.length) lines.push(`Not signed yet: ${unsigned.map((u) => `@${u.login}`).join(', ')}`);
  if (unlinked.length) {
    lines.push(
      `Commits by ${unlinked.map((n) => `**${n}**`).join(', ')} use an e-mail address that is linked to no GitHub account. ` +
        'Add that address to your GitHub account (or amend the commits), then comment `recheck`.',
    );
  }
  lines.push('', 'Comment `recheck` to run the check again.');
  return lines.join('\n');
}

// Keeps a single comment: creates it when someone still has to sign, updates it afterwards.
async function upsertComment(github, repo, number, body, needed) {
  const comments = await github.paginate(github.rest.issues.listComments, { ...repo, issue_number: number, per_page: 100 });
  const mine = comments.find((c) => c.body && c.body.startsWith(MARKER));
  if (mine) {
    if (mine.body !== body) await github.rest.issues.updateComment({ ...repo, comment_id: mine.id, body });
  } else if (needed) {
    await github.rest.issues.createComment({ ...repo, issue_number: number, body });
  }
}

// After a signature or recheck, re-runs the pull request's latest pull_request_target run of this
// workflow, so the check shown on the pull request reflects it.
async function rerunPullRequestCheck(github, repo, headSha) {
  const { data } = await github.rest.actions.listWorkflowRuns({
    ...repo,
    workflow_id: WORKFLOW,
    event: 'pull_request_target',
    head_sha: headSha,
    per_page: 1,
  });
  const run = data.workflow_runs[0];
  if (!run) return false;
  if (run.status !== 'completed') return true;
  await github.rest.actions.reRunWorkflow({ ...repo, run_id: run.id });
  return true;
}

module.exports = async ({ github, context, core }) => {
  const repo = context.repo;
  const payload = context.payload;

  if (context.eventName === 'pull_request_target' && payload.action === 'closed') {
    if (payload.pull_request.merged) {
      await github.rest.issues.lock({ ...repo, issue_number: payload.pull_request.number });
    }
    return;
  }

  let number;
  let comment;
  if (context.eventName === 'issue_comment') {
    if (!payload.issue.pull_request || payload.issue.state !== 'open') return;
    const text = (payload.comment.body || '').trim();
    if (text !== SIGN_TEXT && text !== RECHECK) return;
    number = payload.issue.number;
    comment = { text, user: payload.comment.user, id: payload.comment.id, created_at: payload.comment.created_at };
  } else if (context.eventName === 'pull_request_target') {
    number = payload.pull_request.number;
  } else {
    return;
  }

  const { users, unlinked } = await authors(github, repo, number);
  let { doc } = await readSignatures(github, repo);
  const signedIds = new Set(doc.signedContributors.map((s) => s.id));

  if (comment && comment.text === SIGN_TEXT && users.some((u) => u.id === comment.user.id) && !signedIds.has(comment.user.id)) {
    const { data: r } = await github.rest.repos.get(repo);
    await recordSignature(github, repo, {
      name: comment.user.login,
      id: comment.user.id,
      comment_id: comment.id,
      created_at: comment.created_at,
      repoId: r.id,
      pullRequestNo: number,
    }, number);
    signedIds.add(comment.user.id);
    core.info(`Recorded the signature of @${comment.user.login}.`);
  }

  const unsigned = users.filter((u) => !signedIds.has(u.id));
  const ok = !unsigned.length && !unlinked.length;
  await upsertComment(github, repo, number, commentBody(repo, unsigned, unlinked), !ok);

  if (comment) {
    // A comment's run is not attached to the pull request's commit: re-run the check that is.
    const { data: pr } = await github.rest.pulls.get({ ...repo, pull_number: number });
    if (!(await rerunPullRequestCheck(github, repo, pr.head.sha))) {
      core.info('No earlier CLA run for this pull request to re-run.');
    }
    return;
  }

  if (ok) core.info('All contributors have signed the CLA.');
  else core.setFailed(`CLA not signed: ${[...unsigned.map((u) => '@' + u.login), ...unlinked].join(', ')}`);
};

module.exports.SIGN_TEXT = SIGN_TEXT;
