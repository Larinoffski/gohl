// Scenario "single": see loadtest/lib.js for the parameters and the data shape.
import { define } from './lib.js';

const s = define({ name: 'single', batch: 1, dup: false, rates: [500,1000,2000,4000,6000,8000,12000,16000] });
export const options = s.options;
export const teardown = s.teardown;
export const handleSummary = s.handleSummary;
export default s.run;
