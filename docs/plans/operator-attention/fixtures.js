// Synthetic review data. No identifiers refer to a live campaign.
const archive = {
  key: 'archive', objective: 'Rebuild searchable operations history across the archive',
  question: 'Which archive should ship at 11:30?', owner: 'Mira', verifier: 'Nia',
  deadline: '11:30', consequence: 'A release with a missing segment would leave some operations unsearchable.',
  ask: 'Mira can restore the index. Only the release owner can accept a coverage gap or move the cut.',
  options: [
    ['Hold candidate A for a checksum', 'Keep the current archive available. The release may miss its 11:30 cut.'],
    ['Publish snapshot B with a disclosed gap', 'B passed its 08:00 check. Searches would omit the later interval until Mira repairs A.']
  ]
};
const otherIssues = [
  ['export', 'Reporting export', 'Move the reporting handoff?', 'Sol', '12:00', 'The approved reporting window overlaps the recipient’s maintenance. Sol needs the owner to accept a later delivery.'],
  ['retention', 'Index retention', 'Extend retention for the audit window?', 'Eli', '12:15', 'A longer retention period needs approval before the scheduled cleanup.'],
  ['access', 'Access review', 'Approve the restricted reviewer?', 'Inez', '12:30', 'An independent reviewer needs explicit access to the restricted evidence set.'],
  ['storage', 'Temporary storage', 'Approve the additional volume?', 'Tao', '13:00', 'The rebuild would exceed the approved temporary storage allocation.'],
  ['mirror', 'Regional mirror cutover', 'Choose a maintenance window?', 'Ada', '14:00', 'Two regional operators offered different windows. The service owner sets the outage window.'],
  ['schema', 'Reporting schema freeze', 'Move the compatibility cutoff?', 'Remy', 'Unknown', 'Consumers use two schema versions and nobody has approved retiring the older version.']
];
const observations = [
  {id:'manifest-184', version:1, time:'09:42', kind:'Independent check', by:'Nia · verification station', title:'Segment 17 absent from candidate A', text:'Manifest comparison for archive candidate A: 31 of 32 expected segments present. Segment 17 has no matching checksum. This check predates the reported restore.', scope:'Candidate A / segment 17'},
  {id:'restore-62', version:1, time:'10:06', kind:'Agent report', by:'Mira · archive station', title:'Restore reported complete', text:'Mira reports that the source segment was restored. The report contains no post-restore checksum for the assembled index. It changes the question, but cannot establish searchable coverage.', scope:'Candidate A / segment 17'},
  {id:'ask-27', version:1, time:'10:10', kind:'Owner request', by:'Mira · archive station', title:'Release disposition requested', text:'Choose whether to hold candidate A for Nia’s independent check or publish snapshot B with its gap disclosed. The release owner must decide before the 11:30 cut.', scope:'Archive release / 11:30'}
];
// Three distinct station identities, one explicit case link. Includes the two sources above.
const members = [
  ...observations.slice(0,2).map(x=>({id:x.id,source:x.by.split(' · ')[0],text:x.title})),
  ...Array.from({length:21},(_,i)=>({
    id:'obs-'+(101+i), source:['Mira','Nia','Index station'][i%3],
    text:['Restore retry recorded','Manifest comparison requested','Segment lookup still incomplete'][i%3]
  }))
];
const scenarioNames = {
  healthy:'Ordinary work', issue:'Owner decision', returning:'Returning after an absence',
  busy:'Seven independent decisions', stale:'Source disconnected'
};
