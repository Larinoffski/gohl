// Scenario "outage": see loadtest/lib.js for the parameters and the data shape.
import { define } from './lib.js';

const s = define({ name: 'outage', batch: 1, dup: false, rates: [1], outage: true });
export const options = s.options;
export const teardown = s.teardown;
export const handleSummary = s.handleSummary;
export default s.run;
