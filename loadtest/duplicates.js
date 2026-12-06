// Scenario "duplicates": see loadtest/lib.js for the parameters and the data shape.
import { define } from './lib.js';

const s = define({ name: 'duplicates', batch: 100, dup: true, rates: [10,25,50,100,150,200,300,400] });
export const options = s.options;
export const teardown = s.teardown;
export const handleSummary = s.handleSummary;
export default s.run;
