// The "i" popover that explains local drafts (next to the New draft buttons, the drafts panel and
// inside the draft dialog). One text, so every place says the same thing.
import InfoTip, { TipSection } from '../../components/InfoTip';

const code = 'font-mono text-[12px] text-gray-800';

export default function DraftInfoTip({ variant = 'any', className }: { variant?: 'story' | 'test_case' | 'any'; className?: string }) {
  const what = variant === 'story' ? 'story drafts' : variant === 'test_case' ? 'test case drafts' : 'drafts';
  return (
    <InfoTip label={`About ${what}`} title={variant === 'test_case' ? 'Test case drafts' : variant === 'story' ? 'Story drafts' : 'Drafts'} className={className}>
      <TipSection heading="What a draft is">
        A story or test case that exists only in the QA tool (its code starts with <span className={code}>L-</span>). It is not in the automation repo’s catalogue yet.
      </TipSection>
      <TipSection heading="Why create drafts">
        Write and review new stories and test cases (by hand, with the AI composer, or proposed by GAOS) without touching the repo. Batch several into one reviewed pull
        request, and throw bad ideas away cheaply.
      </TipSection>
      <TipSection heading="While it is a draft">
        <ul className="list-disc pl-4 space-y-0.5">
          <li>Visible and searchable here; edit or delete it freely.</li>
          <li>It cannot be run or automated yet: that needs the published <span className={code}>TC-</span> code.</li>
          <li>It is not in the automation repo, the GAOS catalogue or catalogue reports yet.</li>
          <li>
            Its <span className={code}>L-</span> code changes when it is published.
          </li>
          <li>It is locked while its publish is running.</li>
          {variant === 'test_case' && <li>Give it a story of the same epic. Without one, publishing puts it under a new, generic story.</li>}
        </ul>
      </TipSection>
      <TipSection heading="How it stops being a draft">
        Open <strong>Local drafts</strong>, find its epic and press <strong>Publish</strong>. The tool assigns the real <span className={code}>US-</span>/
        <span className={code}>TC-</span> codes, writes them into the epic file and opens a pull request. Once a person merges it and the next sync runs, the draft becomes
        a normal catalogue entry: results, links and translations move to the new code, and the old link redirects. A case without a story gets a story automatically,
        and anything that blocks publishing is listed first.
      </TipSection>
    </InfoTip>
  );
}
